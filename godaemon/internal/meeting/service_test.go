package meeting

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/meeting/joiner"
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

type fakeCall struct {
	*fakeAudio
	captions chan Caption
	redials  chan bool
	hung     atomic.Int32
	open     atomic.Bool
	stays    chan struct{}
}

func (c *fakeCall) Listen(on bool)           { c.open.Store(on) }
func (c *fakeCall) Captions() <-chan Caption { return c.captions }
func (c *fakeCall) Redials() <-chan bool     { return c.redials }
func (c *fakeCall) Steps() []any             { return []any{"listening_ms", 5} }
func (c *fakeCall) HangUp(ctx context.Context) error {
	c.hung.Add(1)
	if c.stays != nil {
		select {
		case <-c.stays:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	return nil
}

type fake struct {
	*fakeAudio
	call             *fakeCall
	captions         chan Caption
	redials          chan bool
	dialling         time.Duration
	joining          time.Duration
	dialErr, joinErr error
	dialled          string
	prepared         atomic.Int32
	discarded        atomic.Int32
	prepareErr       error
	preparing        time.Duration
	count            atomic.Int32
	changes          chan PageState
	leaves, bad      atomic.Int32
	gates            [2]bool
	slideCmds        []string
	joinerMeeting    string
	slideMeetingID   string
	slideSharing     bool
	slideShareReply  any
	slideOnShare     func()
	slideOnState     func()
	slideUnsent      int
	slidePhase       string
	slideEnded       string
	slideShowFail    bool
	slideStateErr    error
	slideStopFails   bool
	slideWriteFails  int
	slideFailPage    int
	slideMarkReply   any
	slideMarkErr     error
	slideClearErr    error
	slideOnMark      func()
	slideOnClear     func()
	slideMarkSent    []string
	slideShown       []*SlideMark
	slideDecks       []int
	slideMarkQueue   []any
	alone            time.Time
	reading, setting atomic.Pointer[func()]
	closings         atomic.Uint64
	left             string
	onLeave          func()
	events           []string
}

func nap(ctx context.Context, d time.Duration) error {
	select {
	case <-time.After(d):
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}
func (f *fake) Dial(ctx context.Context, _ *voicecall.MeetingReservation, bot, name, _ string) (Call, error) {
	f.dialled = bot + " " + name
	if err := nap(ctx, f.dialling); err != nil {
		return nil, err
	}
	if f.dialErr != nil {
		return nil, f.dialErr
	}
	return f.call, nil
}
func (f *fake) Prepare(ctx context.Context) error {
	f.prepared.Add(1)
	if err := nap(ctx, f.preparing); err != nil {
		return err
	}
	return f.prepareErr
}
func (f *fake) Discard()     { f.discarded.Add(1) }
func (f *fake) Steps() []any { return []any{"page_ms", 7} }
func (f *fake) Join(ctx context.Context, _, _, _ string) error {
	if err := nap(ctx, f.joining); err != nil {
		return err
	}
	return f.joinErr
}
func (f *fake) SetGates(_ context.Context, l, s bool, seen uint64) error {
	if fn := f.setting.Swap(nil); fn != nil {
		(*fn)()
	}
	if (l || s) && seen != f.closings.Load() {
		return ErrState
	}
	f.gates = [2]bool{l, s}
	return nil
}
func (f *fake) Slides(_ context.Context, meetingID, cmd string, label string) (any, error) {
	f.slideMeetingID = meetingID
	if f.joinerMeeting != "" && f.joinerMeeting != meetingID {
		return nil, &joiner.Error{Code: joiner.CodeMeetingChanged, Message: "meeting changed"}
	}
	if cmd == "share" {
		f.slideCmds = append(f.slideCmds, cmd+":"+label)
	} else {
		f.slideCmds = append(f.slideCmds, cmd)
	}
	if cmd == "state" {
		if f.slideOnState != nil {
			f.slideOnState()
		}
		if f.slideStateErr != nil {
			return nil, f.slideStateErr
		}
		m := map[string]any{"sharing": f.slideSharing, "slide": 1}
		if f.slidePhase != "" {
			m["phase"] = f.slidePhase
		}
		if f.slideEnded != "" {
			m["ended"] = f.slideEnded
		}
		return m, nil
	}
	if cmd == "mark" {
		f.slideMarkSent = append(f.slideMarkSent, label)
		if f.slideOnMark != nil {
			f.slideOnMark()
		}
		if len(f.slideMarkQueue) > 0 {
			next := f.slideMarkQueue[0]
			f.slideMarkQueue = f.slideMarkQueue[1:]
			if err, failed := next.(error); failed {
				return nil, err
			}
			return next, nil
		}
		if f.slideMarkReply != nil || f.slideMarkErr != nil {
			return f.slideMarkReply, f.slideMarkErr
		}
	}
	if cmd == "clear_mark" && f.slideOnClear != nil {
		f.slideOnClear()
	}
	if cmd == "clear_mark" && f.slideClearErr != nil {
		return nil, f.slideClearErr
	}
	if cmd == "stop" && f.slideStopFails {
		return false, nil
	}
	if cmd == "written" {
		if f.slideWriteFails > 0 {
			f.slideWriteFails--
			return map[string]any{"written": false, "frames": float64(-1)}, nil
		}
		return map[string]any{"written": true, "frames": float64(3 - f.slideUnsent)}, nil
	}
	if cmd == "share" {
		if f.slideOnShare != nil {
			f.slideOnShare()
		}
		if f.slideShareReply != nil {
			return f.slideShareReply, nil
		}
		return map[string]any{"ok": true}, nil
	}
	return true, nil
}
func (f *fake) ShowSlide(_ context.Context, meetingID string, page int, jpeg []byte, show ...SlideShow) (bool, error) {
	f.slideMeetingID = meetingID
	if f.joinerMeeting != "" && f.joinerMeeting != meetingID {
		return false, &joiner.Error{Code: joiner.CodeMeetingChanged, Message: "meeting changed"}
	}
	f.slideCmds = append(f.slideCmds, "page:"+strconv.Itoa(page))
	if f.slideShowFail || page == f.slideFailPage {
		return false, nil
	}
	var shown SlideShow
	if len(show) > 0 {
		shown = show[0]
	}
	f.slideShown = append(f.slideShown, shown.Mark)
	f.slideDecks = append(f.slideDecks, shown.Deck)
	f.slideSharing = true
	return true, nil
}
func (f *fake) Participants() <-chan PageState { return f.changes }
func (f *fake) State() PageState {
	if fn := f.reading.Swap(nil); fn != nil {
		(*fn)()
	}
	return PageState{Participants: int(f.count.Load()), Listen: f.gates[0], Speak: f.gates[1], AloneUntil: f.alone, Closings: f.closings.Load()}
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
	f.leaves.Add(1)
	if f.onLeave != nil {
		f.onLeave()
	}
	if f.bad.Add(-1) >= 0 {
		return ErrCleanup
	}
	return nil
}
func setup(t *testing.T) (*Service, *fake) {
	t.Helper()
	f := &fake{changes: make(chan PageState, 1), fakeAudio: audio(), captions: make(chan Caption), redials: make(chan bool)}
	f.call = &fakeCall{fakeAudio: audio(), captions: f.captions, redials: f.redials}
	f.count.Store(2)
	s, err := New(t.Context(), Config{Phone: f, Joiner: f, Calls: &voicecall.Service{}, Dir: t.TempDir(), Entry: func(_ context.Context, id string) bool { return id != "other" }, Eligible: func(_ context.Context, id string) bool { return id == "bot" }, Emit: func(_ context.Context, kind string, v any) error {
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

func (s *Service) awake() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.current.voice.fresh = false
}
func (s *Service) press(listen bool, speak string) (Meeting, error) {
	v := s.Current()
	if v == nil {
		v = &Meeting{}
	}
	return s.Gates(Press{v.ID, v.Gate, listen, speak})
}
func listening(t *testing.T, s *Service) {
	t.Helper()
	if _, err := s.press(true, SpeakOff); err != nil {
		t.Fatal(err)
	}
}
func start(t *testing.T, s *Service) {
	t.Helper()
	v, err := s.Start(t.Context(), "bot", testLink, marker)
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
		if _, err := s.press(true, SpeakFree); err == nil {
			t.Fatal("opened before join")
		}
		start(t, s)
		s.awake()
		check := func(from, to *fakeAudio, want byte) {
			from.in <- Frame{1}
			if got := <-to.out; got[0] != want {
				t.Fatalf("audio=%d want %d", got[0], want)
			}
			synctest.Wait()
		}
		check(f.fakeAudio, f.call.fakeAudio, 0)
		check(f.call.fakeAudio, f.fakeAudio, 0)
		if _, err := s.press(true, SpeakOff); err != nil {
			t.Fatal(err)
		}
		check(f.fakeAudio, f.call.fakeAudio, 0)
		check(f.fakeAudio, f.call.fakeAudio, 1)
		check(f.call.fakeAudio, f.fakeAudio, 0)
		if _, err := s.press(false, SpeakFree); err != nil {
			t.Fatal(err)
		}
		check(f.call.fakeAudio, f.fakeAudio, 1)
		check(f.fakeAudio, f.call.fakeAudio, 0)
		f.captions <- Caption{Who: "claude", Text: "離開會議"}
		f.captions <- Caption{Who: "user", Text: "Do not leave the meeting."}
		advance(2 * time.Second)
		if s.Current().State != InMeeting || len(s.Captions(1)) != 1 {
			t.Fatal(s.Current())
		}
		f.captions <- Caption{Who: "user", Text: "Please leave the meeting!"}
		synctest.Wait()
		v := s.Current()
		if v.State != Ended || v.Speak != SpeakOff || f.left != v.ID || f.call.hung.Load() != 1 || f.gates != [2]bool{} {
			t.Fatal(v)
		}
	})
}
func TestSafetyStops(t *testing.T) {
	for _, reason := range []string{"one", "page", "call", "limit", "voice", "button"} {
		t.Run(reason, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				s, f := setup(t)
				start(t, s)
				if _, err := s.press(true, SpeakFree); err != nil {
					t.Fatal(err)
				}
				switch reason {
				case "one":
					f.update(1)
					f.done <- codedError{"participant_left"}
				case "page":
					close(f.done)
				case "call":
					f.call.done <- errors.New(marker)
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
				want := map[string]string{"one": "user_left", "page": "connection_lost", "call": "connection_lost", "limit": "time_over", "voice": "left_by_voice", "button": "left_by_user"}
				if v.EndReason != want[reason] {
					t.Fatalf("got end %s", v.EndReason)
				}
				if v.Listen || v.Speak != SpeakOff || v.State != Ended && v.State != Failed || f.left != v.ID || f.call.hung.Load() != 1 || f.gates != [2]bool{} {
					t.Fatal(v)
				}
				if strings.Contains(strings.Join(f.events, ""), marker) {
					t.Fatal("leak")
				}
			})
		})
	}
}
func TestWholeLeavePhrases(t *testing.T) {
	m := newNameMatcher(defaultName, nil)
	for _, text := range []string{
		"Claude 請離開", "Claude、請離開會議。", "請離開", "Claude可以離開了", "Claude，请离开会议！", "请离开", "可以离开了", "Claude, please leave the meeting!",
		"弱雞，請離開會議", "弱鸡，请离开会议。", "若鸡，请离开会议。", "洛基，请离开会议。", "诺基请离开会议", "若姬，離開會議吧", "肉鸡，请离开会议。", "弱鸡，你先离开吧。", "嗨，弱雞，請離開會議，謝謝。", "弱雞，離開", "弱雞，你可以離開了。", "弱鸡，请离开这个会议。",
	} {
		if !spokenLeave(text, m) {
			t.Errorf("missed %q", text)
		}
	}
	for _, text := range []string{
		"他請離開會議的人等一下", "不要請離開", "She said leave the meeting", "Claude，請離開會議後再回來", "離開", "離開會議吧",
		"別讓弱雞離開會議", "不要叫弱雞離開", "弱雞，不要離開會議", "弱雞說他離開會議", "邏輯離開", "老王，請離開會議", "弱雞", "",
	} {
		if spokenLeave(text, m) {
			t.Errorf("accepted %q", text)
		}
	}
	for name, text := range map[string]string{"Old Joe": "Old Joe, please leave the meeting.", "小克": "小克请离开会议"} {
		if !spokenLeave(text, newNameMatcher(name, nil)) {
			t.Errorf("missed %q", text)
		}
	}
}
func TestCountChangesPreservePressAndGates(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s, f := setup(t)
		start(t, s)
		v := *s.Current()
		press := Press{v.ID, v.Gate, true, SpeakCalled}
		for _, n := range []int{3, 1, -1, 4, 2} {
			f.count.Store(int32(n))
			f.changes <- f.State()
			synctest.Wait()
			if got := s.Current(); got.Gate != press.Gate || got.Listen != v.Listen || got.Speak != v.Speak {
				t.Fatal(got)
			}
			var err error
			v, err = s.Gates(press)
			if err != nil || !v.Listen || v.Speak != SpeakCalled {
				t.Fatal(v, err)
			}
		}
		s.Leave()
		synctest.Wait()
	})
}
func TestOnlyKnownFailureCodesReachUsers(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s, f := setup(t)
		for _, code := range []string{"refused", "bad_password", "form_changed", "no_browser", "mac_host_offline", marker} {
			f.joinErr = codedError{code}
			if _, err := s.Start(t.Context(), "bot", testLink, marker); err != nil {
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

func TestTheCallAndThePageStartTogether(t *testing.T) {
	for _, c := range []struct{ dial, join time.Duration }{{6 * time.Second, 4 * time.Second}, {4 * time.Second, 6 * time.Second}} {
		synctest.Test(t, func(t *testing.T) {
			s, f := setup(t)
			f.dialling, f.joining = c.dial, c.join
			if _, err := s.Start(t.Context(), "bot", testLink, marker); err != nil {
				t.Fatal(err)
			}
			advance(5 * time.Second)
			v := s.Current()
			if first := c.join < c.dial; v.Ready == first || (v.State == InMeeting) != first || f.dialled != "bot 弱雞" {
				t.Fatalf("%+v %q", v, f.dialled)
			}
			if _, err := s.press(true, SpeakCalled); err != ErrState {
				t.Fatal("opened before the bot was ready", err)
			}
			advance(time.Second)
			if v := s.Current(); v.State != InMeeting || !v.Ready || v.Listen || v.Speak != SpeakOff {
				t.Fatal(v)
			}
			if _, err := s.press(true, SpeakCalled); err != nil {
				t.Fatal(err)
			}
			s.Leave()
			synctest.Wait()
		})
	}
}

func TestOneFailingSideClosesTheOther(t *testing.T) {
	for _, c := range []struct {
		want string
		set  func(*fake)
	}{
		{"bot_draft", func(f *fake) { f.dialErr, f.joining = codedError{"bot_draft"}, time.Hour }},
		{"bot_dialog", func(f *fake) { f.dialErr, f.dialling = codedError{"bot_dialog"}, time.Second }},
		{"refused", func(f *fake) { f.joinErr, f.dialling = codedError{"refused"}, time.Hour }},
		{"form_changed", func(f *fake) { f.joinErr, f.joining = codedError{"form_changed"}, time.Second }},
	} {
		synctest.Test(t, func(t *testing.T) {
			s, f := setup(t)
			c.set(f)
			if _, err := s.Start(t.Context(), "bot", testLink, marker); err != nil {
				t.Fatal(err)
			}
			advance(2 * time.Second)
			v := s.Current()
			if v.State != Failed || v.Error == nil || v.Error.Code != c.want || v.Error.Message == "" || f.left != v.ID || v.Ready {
				t.Fatalf("%s: %+v", c.want, v)
			}
			if up := f.dialErr == nil && f.dialling == 0; up != (f.call.hung.Load() == 1) {
				t.Errorf("%s: hung up %d times", c.want, f.call.hung.Load())
			}
			slot, ok := s.cfg.Calls.ReserveMeetingFor(t.Context(), "bot")
			if !ok {
				t.Fatal("the audio stays taken")
			}
			slot.Release()
		})
	}
}

func TestOnlyThePageIsClosedAgain(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s, f := setup(t)
		start(t, s)
		f.bad.Store(2)
		s.Leave()
		synctest.Wait()
		slot, ok := s.cfg.Calls.ReserveMeetingFor(t.Context(), "bot")
		if !ok {
			t.Fatal("phone calls wait for the browser")
		}
		slot.Release()
		if raw, err := os.ReadFile(s.path()); err != nil || string(raw) != s.Current().ID {
			t.Fatal("missing or unsafe record")
		}
		if _, err := s.Start(t.Context(), "bot", testLink, marker); err != ErrBusy {
			t.Fatal(err)
		}
		advance(time.Second)
		if f.leaves.Load() != 2 {
			t.Fatal("first retry")
		}
		advance(2 * time.Second)
		if _, err := os.Stat(s.path()); f.leaves.Load() != 3 || !os.IsNotExist(err) {
			t.Fatal("second retry", err)
		}
		start(t, s)
		s.Leave()
		synctest.Wait()
	})
}

func TestANewDaemonClosesThePageOfTheOldOne(t *testing.T) {
	const id = "01ARZ3NDEKTSV4RRFFQ69G5FAV"
	for raw, want := range map[string]string{id: id, id + "\nhome": id, "": "", "nonsense\nhome": "", "../../etc": ""} {
		synctest.Test(t, func(t *testing.T) {
			s, f := setup(t)
			if err := os.WriteFile(s.path(), []byte(raw), 0o600); err != nil {
				t.Fatal(err)
			}
			f.left = "unset"
			f.bad.Store(1)
			next, err := New(t.Context(), s.cfg)
			if err != nil {
				t.Fatal(err)
			}
			advance(time.Millisecond)
			if _, err := next.Start(t.Context(), "bot", testLink, marker); err != ErrBusy || f.leaves.Load() != 1 {
				t.Fatal("free before the cleanup", err)
			}
			advance(time.Second)
			if f.left != want || f.leaves.Load() != 2 {
				t.Errorf("left %q after %d tries", f.left, f.leaves.Load())
			}
			if kept, err := os.ReadFile(s.path() + ".unreadable"); want == "" && (err != nil || string(kept) != raw) {
				t.Errorf("set aside: %q %v", kept, err)
			}
			start(t, next)
			next.Leave()
			synctest.Wait()
		})
	}
}
