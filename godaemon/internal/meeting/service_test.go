package meeting

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/voicecall"
)

type fakeAudio struct {
	done    chan error
	in, out chan Frame
}

func audio() *fakeAudio                 { return &fakeAudio{make(chan error, 1), make(chan Frame), make(chan Frame)} }
func (a *fakeAudio) Done() <-chan error { return a.done }
func (a *fakeAudio) ReadFrame(ctx context.Context, f *Frame) error {
	select {
	case *f = <-a.in:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}
func (a *fakeAudio) WriteFrame(ctx context.Context, f *Frame) error {
	select {
	case a.out <- *f:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

type fake struct {
	*fakeAudio
	guest            *fakeAudio
	captions         chan Caption
	redials          chan bool
	count            atomic.Int32
	changes          chan PageState
	joinErr, stopErr error
	gates            [2]bool
	alone            time.Time
	reading          atomic.Pointer[func()]
	left, stopped    string
	unfinished       atomic.Bool
	asked            atomic.Int32
	onLeave          func()
	wishes           []string
	brief            string
	wait             chan struct{}
	events           []string
}

func (f *fake) Briefing(context.Context, string) (string, error)             { return f.brief, nil }
func (f *fake) Start(context.Context, string, string, string) (Audio, error) { return f.guest, nil }
func (f *fake) Captions() <-chan Caption                                     { return f.captions }
func (f *fake) Redials() <-chan bool                                         { return f.redials }
func (f *fake) Wishes(context.Context) ([]string, error) {
	f.asked.Add(1)
	if f.wait != nil {
		<-f.wait
	}
	return f.wishes, nil
}
func (f *fake) Stop(_ context.Context, id string) error {
	f.stopped = id
	if f.unfinished.Load() {
		return ErrUnfinished
	}
	return f.stopErr
}
func (f *fake) Join(context.Context, string, string, string) error { return f.joinErr }
func (f *fake) SetGates(_ context.Context, l, s bool) error        { f.gates = [2]bool{l, s}; return nil }
func (f *fake) Participants() <-chan PageState                     { return f.changes }
func (f *fake) State() PageState {
	if fn := f.reading.Swap(nil); fn != nil {
		(*fn)()
	}
	return PageState{Participants: int(f.count.Load()), Listen: f.gates[0], Speak: f.gates[1], AloneUntil: f.alone}
}
func (f *fake) update(n int) {
	f.count.Store(int32(n))
	f.gates = [2]bool{}
	f.changes <- f.State()
	synctest.Wait()
}

type codedError struct{ code string }

func (e codedError) Error() string             { return marker }
func (e codedError) Problem() (string, string) { return e.code, marker }

func (f *fake) Leave(_ context.Context, id string) error {
	f.left = id
	if f.onLeave != nil {
		f.onLeave()
	}
	return nil
}
func setup(t *testing.T) (*Service, *fake) {
	t.Helper()
	f := &fake{changes: make(chan PageState, 1), brief: "terms", fakeAudio: audio(), guest: audio(), captions: make(chan Caption), redials: make(chan bool)}
	f.count.Store(2)
	s, err := New(t.Context(), Config{Host: "home", RecoverGuest: func(context.Context) bool { return true }, Guest: f, Joiner: f, Calls: &voicecall.Service{}, Dir: t.TempDir(), Entry: func(_ context.Context, id string) bool { return id != "other" }, Eligible: func(_ context.Context, id string) bool { return id == "bot" }, Emit: func(_ context.Context, kind string, v any) error {
		data, err := json.Marshal(v)
		f.events = append(f.events, kind+string(data))
		return err
	}})
	if err != nil {
		t.Fatal(err)
	}
	return s, f
}

const marker = "test-marker-923"
const testLink = "https" + "://" + marker + ".invalid"

func start(t *testing.T, s *Service) {
	t.Helper()
	v, err := s.Start(t.Context(), "bot", testLink, marker, "terms")
	if err != nil || v.State != Joining {
		t.Fatal(v, err)
	}
	synctest.Wait()
	if v := s.Current(); v.State != InMeeting || v.Listen || v.Speak != SpeakOff || v.Participants == nil || *v.Participants != 2 || v.AloneUntil != nil {
		t.Fatal(v)
	}
}
func advance(d time.Duration) { <-time.After(d); synctest.Wait() }
func TestGatesAndLeave(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s, f := setup(t)
		if _, err := s.Gates(true, SpeakFree); err == nil {
			t.Fatal("opened before join")
		}
		if _, err := s.Prepare(t.Context(), "bot"); err != nil {
			t.Fatal(err)
		}
		synctest.Wait()
		if v := s.Current(); v.State != Ready || v.Briefing != "terms" {
			t.Fatal(v)
		}
		slot, ok := s.cfg.Calls.ReserveMeeting()
		if !ok {
			t.Fatal("briefing took audio")
		}
		slot.Release()
		start(t, s)
		check := func(from, to *fakeAudio, want byte) {
			from.in <- Frame{1}
			if got := <-to.out; got[0] != want {
				t.Fatalf("audio=%d want %d", got[0], want)
			}
			synctest.Wait()
		}
		check(f.fakeAudio, f.guest, 0)
		check(f.guest, f.fakeAudio, 0)
		if _, err := s.Gates(true, SpeakOff); err != nil {
			t.Fatal(err)
		}
		check(f.fakeAudio, f.guest, 0)
		check(f.fakeAudio, f.guest, 1)
		check(f.guest, f.fakeAudio, 0)
		if _, err := s.Gates(false, SpeakFree); err != nil {
			t.Fatal(err)
		}
		check(f.guest, f.fakeAudio, 1)
		check(f.fakeAudio, f.guest, 0)
		f.captions <- Caption{Who: "claude", Text: "離開會議"}
		f.captions <- Caption{Who: "user", Text: "Do not leave the meeting."}
		advance(2 * time.Second)
		if s.Current().State != InMeeting || len(s.Captions(1)) != 1 {
			t.Fatal(s.Current())
		}
		f.wishes = []string{"ask later", "second"}
		f.captions <- Caption{Who: "user", Text: "Please leave the meeting!"}
		synctest.Wait()
		v := s.Current()
		if v.State != Ended || !slices.Equal(v.Wishes, f.wishes) || v.Speak != SpeakOff || f.left != v.ID || f.stopped != v.ID || f.gates != [2]bool{} {
			t.Fatal(v)
		}
		if _, err := s.Handled("other", nil); err == nil {
			t.Fatal("wrong id")
		}
		if _, err := s.Handled(v.ID, nil); err != nil || len(s.Current().Wishes) != 0 {
			t.Fatal(err)
		}
	})
}
func TestSafetyStops(t *testing.T) {
	for _, reason := range []string{"one", "three", "unknown", "page", "guest", "limit", "voice", "button"} {
		t.Run(reason, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				s, f := setup(t)
				start(t, s)
				if _, err := s.Gates(true, SpeakFree); err != nil {
					t.Fatal(err)
				}
				switch reason {
				case "one":
					f.update(1)
					f.done <- codedError{"participant_left"}
				case "three":
					f.update(3)
					f.done <- codedError{"other_joined"}
				case "unknown":
					f.update(-1)
					f.done <- codedError{"count_unreadable"}
				case "page":
					close(f.done)
				case "guest":
					f.guest.done <- errors.New(marker)
				case "limit":
					advance(4*time.Hour - time.Second)
					if v := s.Current(); v.State != InMeeting || !v.Listen || v.Speak != SpeakFree {
						t.Fatal("ended before the backstop", v)
					}
				case "voice":
					f.captions <- Caption{Who: "user", Text: "請離開會議。"}
				case "button":
					s.Leave()
				}
				advance(time.Second)
				v := s.Current()
				want := map[string]string{"one": "user_left", "three": "other_joined", "unknown": "count_unreadable", "page": "connection_lost", "guest": "connection_lost", "limit": "time_over", "voice": "left_by_voice", "button": "left_by_user"}
				if v.EndReason != want[reason] {
					t.Fatalf("got end %s", v.EndReason)
				}
				if v.Listen || v.Speak != SpeakOff || v.State != Ended && v.State != Failed || f.left != v.ID || f.stopped != v.ID || f.gates != [2]bool{} {
					t.Fatal(v)
				}
				if strings.Contains(strings.Join(f.events, ""), marker) {
					t.Fatal("leak")
				}
			})
		})
	}
}
func TestWishesBoundAndRecovery(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s, f := setup(t)
		start(t, s)
		f.wait = make(chan struct{})
		s.Leave()
		synctest.Wait()
		if _, ok := s.cfg.Calls.ReserveMeeting(); ok {
			t.Fatal("released during wishes")
		}
		advance(time.Minute)
		if f.stopped == "" {
			t.Fatal("guest not stopped")
		}
		close(f.wait)
		slot, ok := s.cfg.Calls.ReserveMeeting()
		if !ok {
			t.Fatal("reservation not released")
		}
		slot.Release()
		start(t, s)
		f.stopErr = errors.New(marker)
		s.Leave()
		synctest.Wait()
		raw, err := os.ReadFile(s.path())
		if err != nil || string(raw) != s.Current().ID+"\nhome" {
			t.Fatal("missing or unsafe record")
		}
		if _, ok := s.cfg.Calls.ReserveMeeting(); ok {
			t.Fatal("slot released before cleanup")
		}
		if err := s.Shutdown(t.Context()); err != nil {
			t.Fatal(err)
		}
		f.stopErr = nil
		f.stopped = ""
		f.left = ""
		c := s.cfg
		c.Calls = &voicecall.Service{}
		var attempts atomic.Int32
		c.RecoverGuest = func(ctx context.Context) bool {
			if _, ok := ctx.Deadline(); !ok {
				panic("no cleanup deadline")
			}
			return attempts.Add(1) > 2
		}
		recovered, err := New(t.Context(), c)
		if err != nil {
			t.Fatal(err)
		}
		advance(time.Millisecond)
		if attempts.Load() != 1 {
			t.Fatal("missing initial attempt")
		}
		if _, ok := c.Calls.ReserveMeeting(); ok {
			t.Fatal("reserved offline host")
		}
		advance(time.Second)
		if attempts.Load() != 2 {
			t.Fatal("missing retry")
		}
		advance(2 * time.Second)
		if attempts.Load() != 3 || f.stopped != s.Current().ID || f.left != s.Current().ID {
			t.Fatal("missing second retry")
		}
		if _, err := os.Stat(s.path()); !os.IsNotExist(err) {
			t.Fatal("record retained")
		}
		start(t, recovered)
		recovered.Leave()
		synctest.Wait()
	})
}
func TestWishesExpire(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s, f := setup(t)
		start(t, s)
		f.wishes = []string{"pending"}
		s.Leave()
		synctest.Wait()
		if _, err := s.Prepare(t.Context(), "bot"); err != ErrWishesOpen {
			t.Fatal("pending wishes lost")
		}
		advance(24 * time.Hour)
		if len(s.Current().Wishes) != 0 {
			t.Fatal("expired wishes")
		}
	})
}

func TestFinishRetriesWithoutRestart(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s, _ := setup(t)
		var attempts atomic.Int32
		s.cfg.RecoverGuest = func(context.Context) bool { return attempts.Add(1) > 2 }
		start(t, s)
		s.Leave()
		synctest.Wait()
		if attempts.Load() != 1 {
			t.Fatal("initial cleanup")
		}
		advance(time.Second)
		if attempts.Load() != 2 {
			t.Fatal("first retry")
		}
		if _, ok := s.cfg.Calls.ReserveMeeting(); ok {
			t.Fatal("slot released early")
		}
		advance(2 * time.Second)
		if attempts.Load() != 3 {
			t.Fatal("second retry")
		}
		start(t, s)
		s.Leave()
		synctest.Wait()
	})
}

func TestBriefingCharacters(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s, f := setup(t)
		for _, text := range []string{strings.Repeat("term ", 1520), strings.Repeat("字", 16001)} {
			f.brief = text
			if _, err := s.Prepare(t.Context(), "bot"); err != nil {
				t.Fatal(err)
			}
			synctest.Wait()
			want := []rune(text)
			if s.Current().Briefing != string(want[:min(16000, len(want))]) {
				t.Fatal("incorrect briefing")
			}
		}
		if _, err := s.Start(t.Context(), "bot", testLink, marker, f.brief); err != ErrBriefingLong {
			t.Fatal(err)
		}
	})
}

func TestWholeLeavePhrases(t *testing.T) {
	for _, text := range []string{"Claude 請離開", "Claude、請離開會議。", "請離開", "Claude可以離開了", "Claude，请离开会议！", "请离开", "可以离开了", "Claude, please leave the meeting!"} {
		if !spokenLeave(text) {
			t.Errorf("missed %q", text)
		}
	}
	for _, text := range []string{"他請離開會議的人等一下", "不要請離開", "She said leave the meeting", "Claude，請離開會議後再回來"} {
		if spokenLeave(text) {
			t.Errorf("accepted %q", text)
		}
	}
}

func TestBrowserGuardOwnsGraceAndGateChanges(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s, f := setup(t)
		start(t, s)
		for _, n := range []int{1, -1, 3, 2} {
			if _, err := s.Gates(true, SpeakFree); err != nil {
				t.Fatal(err)
			}
			f.update(n)
			advance(time.Second)
			v := s.Current()
			if v.State != InMeeting || v.Listen || v.Speak != SpeakOff || (v.Participants == nil) != (n < 0) {
				t.Fatal(v)
			}
			if n != 2 {
				if _, err := s.Gates(true, SpeakFree); err != ErrState {
					t.Fatal("opened with wrong count")
				}
			}
			f.update(2)
			if s.Current().Listen || s.Current().Speak != SpeakOff {
				t.Fatal("reopened after recovery")
			}
		}
		s.Leave()
		synctest.Wait()
	})
}
func TestOnlyKnownFailureCodesReachUsers(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s, f := setup(t)
		for _, code := range []string{"refused", "bad_password", "form_changed", "no_browser", "guest_host_offline", marker} {
			f.joinErr = codedError{code}
			if _, err := s.Start(t.Context(), "bot", testLink, marker, "terms"); err != nil {
				t.Fatal(err)
			}
			synctest.Wait()
			want := code
			if code == marker {
				want = "connection_lost"
			}
			if v := s.Current(); v.Error == nil || v.Error.Code != want || strings.Contains(strings.Join(f.events, ""), marker) {
				t.Fatal("unsafe or incorrect failure", v.Error)
			}
		}
	})
}
