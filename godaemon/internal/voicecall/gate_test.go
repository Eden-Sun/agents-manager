package voicecall

import (
	"context"
	"strings"
	"testing"
	"time"
)

func TestAMeetingsMicrophoneOnlyTakesSoundWhileListening(t *testing.T) {
	loud := make([]byte, FrameBytes)
	loud[0], loud[1] = 1, 1
	r := talkCall(t, "", 0, MeetingCall{})
	queued := func() int {
		r.c.mic.mu.Lock()
		defer r.c.mic.mu.Unlock()
		return len(r.c.mic.frames)
	}
	give := func() int {
		most := 0
		for range 5 {
			r.c.Mic(r.l, loud, time.Now())
			most = max(most, queued())
		}
		return most
	}
	if give() != 0 {
		t.Error("sound before listening was turned on")
	}
	r.c.Listen(true)
	if give() < 4 {
		t.Error("no sound while listening")
	}
	r.c.Listen(false)
	if n := queued(); n != 0 {
		t.Error(n, "frames stay queued after closing")
	}
	if give() != 0 {
		t.Error("sound after closing")
	}
}

func TestAPhoneCannotTakeOverAMeetingsCall(t *testing.T) {
	r := talkCall(t, "", 0, MeetingCall{})
	if _, _, no := r.s.Resume("b1", r.c.ID, false); no == nil || no.Reason != RefuseBusy {
		t.Error(no)
	}
	select {
	case <-r.l.Closed:
		t.Error("the meeting lost its call", r.l.Final())
	default:
	}
}

func TestAMeetingThatIsCancelledNeverPressesEnter(t *testing.T) {
	for _, when := range []string{"before the call", "after the last look"} {
		t.Run(when, func(t *testing.T) {
			b := newBots()
			s, _ := newService(b)
			slot, _ := s.ReserveMeeting()
			defer slot.Release()
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			if when == "before the call" {
				cancel()
			}
			c := &Call{asked: ctx, endc: make(chan ending, 1)}
			if when != "before the call" {
				cancel()
				if end, stop := c.stopped(context.Background(), &fakeDevice{done: make(chan struct{})}); !stop || end.reason != EndHangup {
					t.Error("not seen without waiting", end, stop)
				}
				return
			}
			_, l, no := slot.Start(ctx, "b1", MeetingCall{})
			if no != nil {
				t.Fatal(no)
			}
			if end := waitEnd(t, l); end.Reason != EndHangup {
				t.Error(end)
			}
			if keys := strings.Join(b.sent(), " "); strings.Contains(keys, "Enter") {
				t.Error(keys)
			}
		})
	}
}

func TestPrintedWordsAreNoVoiceLines(t *testing.T) {
	for name, want := range map[string][]string{
		"words-in-an-answer.txt":   {"user:在这场会议里，你的名字是洛基。", "user:洛基，现在几点？", "claude:现在是", "user:洛基，洛基，听得到吗？", "claude:听得到"},
		"words-from-a-command.txt": {"claude:好的，我查一下。", "claude:抱歉，"},
	} {
		page := fixture(t, name)
		if n := strings.Count(page, "User (voice): ") + strings.Count(page, "Claude (voice): "); n <= len(want) {
			t.Fatal(name, "holds no printed words")
		}
		var got []string
		for _, r := range readTalk(page).rows {
			if r.Who != "" {
				got = append(got, r.Who+":"+r.Text)
			}
		}
		if len(got) != len(want) {
			t.Fatalf("%s: %q", name, got)
		}
		for i := range want {
			if !strings.HasPrefix(got[i], want[i]) {
				t.Errorf("%s: %q, want %q", name, got[i], want[i])
			}
		}
	}
}

func TestAMeetingThatIsEndedStopsItsCall(t *testing.T) {
	b := newBots()
	s, _ := newService(b)
	slot, _ := s.ReserveMeeting()
	defer slot.Release()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	_, l, no := slot.Start(ctx, "b1", MeetingCall{})
	if no != nil {
		t.Fatal(no)
	}
	waitState(t, l, listening)
	cancel()
	if end := waitEnd(t, l); end.Reason != EndHangup || b.shown() {
		t.Error(end)
	}
}

func TestACaptionCarriesTheTimeItWasRead(t *testing.T) {
	r := talkCall(t, "", 0, MeetingCall{})
	began := time.Now()
	r.b.set(func(b *fakeBots) { b.page = name })
	time.Sleep(100 * time.Millisecond)
	late := time.Now()
	for e := range r.l.Events {
		if said, ok := e.(Said); ok {
			if said.At.Before(began.Add(-50*time.Millisecond)) || said.At.After(late.Add(-20*time.Millisecond)) {
				t.Error(said.At.Sub(began))
			}
			return
		}
	}
}
