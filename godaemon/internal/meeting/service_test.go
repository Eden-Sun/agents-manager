package meeting

import (
	"context"
	"encoding/json"
	"errors"
	"os"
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
	count            atomic.Int32
	joinErr, stopErr error
	gates            [2]bool
	left, stopped    string
	wishes           string
	wait             chan struct{}
	events           []string
}

func (f *fake) Briefing(context.Context, string) (string, error)             { return "terms", nil }
func (f *fake) Start(context.Context, string, string, string) (Audio, error) { return f.guest, nil }
func (f *fake) Captions() <-chan Caption                                     { return f.captions }
func (f *fake) Wishes(context.Context) (string, error) {
	if f.wait != nil {
		<-f.wait
	}
	return f.wishes, nil
}
func (f *fake) Stop(_ context.Context, id string) error            { f.stopped = id; return f.stopErr }
func (f *fake) Join(context.Context, string, string, string) error { return f.joinErr }
func (f *fake) SetGates(_ context.Context, l, s bool) error        { f.gates = [2]bool{l, s}; return nil }
func (f *fake) Participants(context.Context) (int, error) {
	n := f.count.Load()
	if n < 0 {
		return 0, errors.New(marker)
	}
	return int(n), nil
}
func (f *fake) Leave(_ context.Context, id string) error { f.left = id; return nil }
func setup(t *testing.T) (*Service, *fake) {
	t.Helper()
	f := &fake{fakeAudio: audio(), guest: audio(), captions: make(chan Caption)}
	f.count.Store(2)
	s, err := New(t.Context(), Config{Host: "home", RecoverGuest: func(context.Context) bool { return true }, Guest: f, Joiner: f, Calls: &voicecall.Service{}, Dir: t.TempDir(), Eligible: func(_ context.Context, id string) bool { return id == "bot" }, Emit: func(_ context.Context, kind string, v any) error {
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
	v, err := s.Start(t.Context(), "bot", testLink, marker, "terms", 0)
	if err != nil || v.State != Joining {
		t.Fatal(v, err)
	}
	synctest.Wait()
	if v := s.Current(); v.State != InMeeting || v.Listen || v.Speak || v.Participants == nil || *v.Participants != 2 || time.Until(*v.EndsAt) != 30*time.Minute {
		t.Fatal(v)
	}
}
func advance(d time.Duration) { <-time.After(d); synctest.Wait() }
func TestGatesAndLeave(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s, f := setup(t)
		if _, err := s.Gates(true, true); err == nil {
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
		if _, err := s.Gates(true, false); err != nil {
			t.Fatal(err)
		}
		check(f.fakeAudio, f.guest, 0)
		check(f.fakeAudio, f.guest, 1)
		check(f.guest, f.fakeAudio, 0)
		if _, err := s.Gates(false, true); err != nil {
			t.Fatal(err)
		}
		check(f.guest, f.fakeAudio, 0)
		check(f.guest, f.fakeAudio, 1)
		check(f.fakeAudio, f.guest, 0)
		f.captions <- Caption{Who: "claude", Text: "離開會議"}
		f.captions <- Caption{Who: "user", Text: "Do not leave the meeting."}
		synctest.Wait()
		if s.Current().State != InMeeting || len(s.Captions(1)) != 1 {
			t.Fatal(s.Current())
		}
		f.wishes = "ask later"
		f.captions <- Caption{Who: "user", Text: "Please leave the meeting!"}
		synctest.Wait()
		v := s.Current()
		if v.State != Ended || v.Wishes != f.wishes || v.Speak || f.left != v.ID || f.stopped != v.ID || f.gates != [2]bool{} {
			t.Fatal(v)
		}
		if _, err := s.Handled("other"); err == nil {
			t.Fatal("wrong id")
		}
		if _, err := s.Handled(v.ID); err != nil || s.Current().Wishes != "" {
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
				if _, err := s.Gates(true, true); err != nil {
					t.Fatal(err)
				}
				switch reason {
				case "one":
					f.count.Store(1)
				case "three":
					f.count.Store(3)
				case "unknown":
					f.count.Store(-1)
				case "page":
					close(f.done)
				case "guest":
					f.guest.done <- errors.New(marker)
				case "limit":
					for _, m := range []int{4, 121} {
						if _, err := s.Limit(m); err == nil {
							t.Fatal("limit accepted")
						}
					}
					if _, err := s.Limit(5); err != nil {
						t.Fatal(err)
					}
					advance(5 * time.Minute)
				case "voice":
					f.captions <- Caption{Who: "user", Text: "請離開會議。"}
				case "button":
					s.Leave()
				}
				advance(time.Second)
				v := s.Current()
				if v.Listen || v.Speak || v.State != Ended && v.State != Failed || f.left != v.ID || f.stopped != v.ID || f.gates != [2]bool{} {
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
		if attempts.Load() != 1 || f.stopped != s.Current().ID || f.left != s.Current().ID {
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
		if attempts.Load() != 3 {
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
		f.wishes = "pending"
		s.Leave()
		synctest.Wait()
		if _, err := s.Prepare(t.Context(), "bot"); err != ErrBusy {
			t.Fatal("pending wishes lost")
		}
		advance(24 * time.Hour)
		if s.Current().Wishes != "" {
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
