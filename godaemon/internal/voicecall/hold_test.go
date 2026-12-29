package voicecall

import (
	"context"
	"testing"
	"time"
)

func holdService(t *testing.T, hold time.Duration) (*Service, *fakeAudio, *fakeBots) {
	t.Helper()
	b := newBots()
	s, a := newService(b)
	s.Timing.Hold = hold
	t.Cleanup(func() { s.Shutdown(5 * time.Second) })
	return s, a, b
}

func TestAHeldCallKeepsItsBotAndItsHostUntilItEnds(t *testing.T) {
	s, _, _ := holdService(t, 2*time.Second)
	c, l, no := s.Start(context.Background(), "b1")
	if no != nil {
		t.Fatal(no)
	}
	waitState(t, l, listening)
	c.Hold(l)
	if h := c.holdView(); !h.Held || h.Deadline == "" {
		t.Fatalf("not held: %+v", h)
	}
	if _, _, no := s.Start(context.Background(), "b1"); no == nil || no.Reason != RefuseBusy {
		t.Fatalf("a held call must still hold the bot: %+v", no)
	}
	time.Sleep(300 * time.Millisecond)
	select {
	case <-c.done:
		t.Fatal("a held call ended before its deadline")
	default:
	}
}

func TestRepeatedHoldSignalsNeverExtendTheDeadline(t *testing.T) {
	s, _, _ := holdService(t, 2*time.Second)
	c, l, _ := s.Start(context.Background(), "b1")
	waitState(t, l, listening)
	c.Hold(l)
	first := c.holdView().Deadline
	time.Sleep(100 * time.Millisecond)
	c.Hold(l)
	c.Detach(l)
	if got := c.holdView().Deadline; got != first {
		t.Fatalf("deadline moved from %s to %s", first, got)
	}
}

func TestTheHoldEndsTheCallAtItsDeadline(t *testing.T) {
	s, _, _ := holdService(t, 300*time.Millisecond)
	c, l, _ := s.Start(context.Background(), "b1")
	waitState(t, l, listening)
	started := time.Now()
	c.Detach(l)
	select {
	case <-c.done:
	case <-time.After(3 * time.Second):
		t.Fatal("the held call never ended")
	}
	if waited := time.Since(started); waited < 250*time.Millisecond {
		t.Fatalf("ended after %v, before the 300ms hold", waited)
	}
}

func TestAResumeAfterTheDeadlineIsRefused(t *testing.T) {
	c := &Call{ID: "c1", BotID: "b1", s: &Service{Timing: Timing{Hold: time.Second}}}
	c.held, c.heldAt = true, time.Now().Add(-2*time.Second)
	link, no := c.reattach(time.Now())
	if link != nil || no == nil || no.Reason != EndHoldExpired {
		t.Fatalf("link %v, refusal %+v", link, no)
	}
}

func TestTheLimitCapsTheHold(t *testing.T) {
	now := time.Now()
	for _, c := range []struct {
		heldAt, limit time.Time
		reason        string
	}{
		{now.Add(-10*time.Minute - time.Second), now.Add(time.Hour), EndHoldExpired},
		{now.Add(-time.Second), now.Add(-time.Millisecond), EndTimeout},
		{now.Add(-time.Second), now.Add(time.Hour), ""},
	} {
		call := &Call{s: &Service{Timing: Timing{Hold: 10 * time.Minute}}, held: true, heldAt: c.heldAt, limitEnd: c.limit}
		end, over := call.overdueLocked(now)
		if over != (c.reason != "") || end.reason != c.reason {
			t.Fatalf("held at %v, limit %v: %+v %v", c.heldAt, c.limit, end, over)
		}
	}
}

func TestAHeldCallGivesTheBotSilenceAndDiscardsTheSpeaker(t *testing.T) {
	s, a, _ := holdService(t, 5*time.Second)
	c, l, _ := s.Start(context.Background(), "b1")
	waitState(t, l, listening)
	c.Hold(l)
	time.Sleep(3 * frameTime)
	before := a.dev.loudCount()
	loud := make([]byte, FrameBytes)
	loud[0] = 1
	for range 5 {
		c.Mic(l, loud, time.Now())
		time.Sleep(frameTime)
	}
	if n := a.dev.loudCount(); n != before {
		t.Fatalf("phone audio reached the bot during a hold: %d", n-before)
	}
	if _, ok := c.Speaker(); ok {
		t.Fatal("speaker audio was kept during a hold")
	}
}

func TestMeetingsAreNotHeldAndKeepTheOldRejoin(t *testing.T) {
	l := &Link{Events: make(chan any, 8), Closed: make(chan struct{})}
	c := &Call{meeting: &MeetingCall{}, link: l, mic: newRing(), speaker: newRing(), s: &Service{Timing: Timing{Rejoin: time.Second}}}
	c.Hold(l)
	if c.held {
		t.Fatal("a meeting was held")
	}
	if got := <-l.Events; got != (Notice{Type: "notice", Code: NoticeHoldUnsupported}) {
		t.Fatalf("%+v", got)
	}
	c.Detach(l)
	if c.held || c.lostAt.IsZero() {
		t.Fatalf("held %v, lost %v", c.held, c.lostAt)
	}
}

func TestHangUpCallEndsAHeldCallOnlyForItsOwnID(t *testing.T) {
	s, _, _ := holdService(t, 5*time.Second)
	c, l, _ := s.Start(context.Background(), "b1")
	waitState(t, l, listening)
	c.Detach(l)
	if s.HangUpCall("b1", "other") || s.HangUpCall("b2", "call-1") {
		t.Fatal("hangup reached a call it does not name")
	}
	if !s.HangUpCall("b1", "call-1") {
		t.Fatal("hangup for the held call was refused")
	}
	select {
	case <-c.done:
	case <-time.After(3 * time.Second):
		t.Fatal("hangup did not end the held call")
	}
}

func TestHoldStatusReportsTheStartAndTheDeadline(t *testing.T) {
	s, _, _ := holdService(t, 2*time.Second)
	c, l, _ := s.Start(context.Background(), "b1")
	waitState(t, l, listening)
	if h, ok := s.HoldStatus("b1", "call-1"); !ok || h.Held {
		t.Fatalf("live call reported %+v %v", h, ok)
	}
	c.Detach(l)
	h, ok := s.HoldStatus("b1", "call-1")
	if !ok || !h.Held || h.HeldAt == "" || h.Deadline == "" {
		t.Fatalf("%+v %v", h, ok)
	}
	at, err1 := time.Parse(holdTimeFormat, h.HeldAt)
	end, err2 := time.Parse(holdTimeFormat, h.Deadline)
	if err1 != nil || err2 != nil || end.Sub(at) != 2*time.Second {
		t.Fatalf("held %s until %s (%v %v)", h.HeldAt, h.Deadline, err1, err2)
	}
	if _, ok := s.HoldStatus("b1", "other"); ok {
		t.Fatal("status for another call")
	}
}
