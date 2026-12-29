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

func heldAtOf(c *Call) time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.heldAt
}

func waitHoldEvent(t *testing.T, l *Link, held bool) Hold {
	t.Helper()
	deadline := time.After(2 * time.Second)
	for {
		select {
		case e := <-l.Events:
			if h, ok := e.(Hold); ok {
				if h.Held != held {
					t.Fatalf("hold event held=%v, want %v: %+v", h.Held, held, h)
				}
				return h
			}
		case <-deadline:
			t.Fatalf("no hold event with held=%v", held)
		}
	}
}

func TestAHeldCallKeepsItsBotAndItsHostUntilItEnds(t *testing.T) {
	s, _, _ := holdService(t, 2*time.Second)
	c, l, no := s.Start(context.Background(), "b1")
	if no != nil {
		t.Fatal(no)
	}
	waitState(t, l, listening)
	c.Hold(l)
	if h, ok := s.HoldStatus("b1", "call-1"); !ok || !h.Held {
		t.Fatalf("not held: %+v %v", h, ok)
	}
	if _, _, no := s.Start(context.Background(), "b2"); no == nil || no.Reason != RefuseBusy {
		t.Fatalf("a held call must still hold the host against another bot: %+v", no)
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
	first := heldAtOf(c)
	time.Sleep(100 * time.Millisecond)
	c.Hold(l)
	c.Detach(l)
	s.HoldStatus("b1", "call-1")
	if got := heldAtOf(c); !got.Equal(first) {
		t.Fatalf("held_at moved from %v to %v", first, got)
	}
}

func TestRepeatedDisconnectsDuringTheReturnNeverResetHeldAt(t *testing.T) {
	s, _, _ := holdService(t, 5*time.Second)
	c, l, _ := s.Start(context.Background(), "b1")
	waitState(t, l, listening)
	c.Detach(l)
	first := heldAtOf(c)
	time.Sleep(50 * time.Millisecond)
	_, l2, no := s.Resume("b1", "call-1", false)
	if no != nil {
		t.Fatalf("%+v", no)
	}
	c.Detach(l2)
	_, l3, no := s.Resume("b1", "call-1", false)
	if no != nil {
		t.Fatalf("%+v", no)
	}
	c.Detach(l3)
	if got := heldAtOf(c); !got.Equal(first) {
		t.Fatalf("held_at moved from %v to %v", first, got)
	}
	if h, _ := s.HoldStatus("b1", "call-1"); !h.Held {
		t.Fatal("a return without a live link released the hold")
	}
}

func TestAReturnIsConfirmedOnlyByALiveLink(t *testing.T) {
	s, _, _ := holdService(t, 5*time.Second)
	c, l, _ := s.Start(context.Background(), "b1")
	waitState(t, l, listening)
	c.Detach(l)
	_, l2, no := s.Resume("b1", "call-1", false)
	if no != nil {
		t.Fatalf("%+v", no)
	}
	c.Alive(l2)
	if h := waitHoldEvent(t, l2, false); h.CallID != "call-1" {
		t.Fatalf("%+v", h)
	}
	if st, _ := s.HoldStatus("b1", "call-1"); st.Held {
		t.Fatal("still held after the live link")
	}
}

func TestAMicFrameConfirmsTheReturnToo(t *testing.T) {
	s, _, _ := holdService(t, 5*time.Second)
	c, l, _ := s.Start(context.Background(), "b1")
	waitState(t, l, listening)
	c.Detach(l)
	_, l2, _ := s.Resume("b1", "call-1", false)
	c.Mic(l2, make([]byte, FrameBytes), time.Now())
	waitHoldEvent(t, l2, false)
}

func TestAResumeAfterTheReconnectWindowNeedsConfirmation(t *testing.T) {
	s, _, _ := holdService(t, 5*time.Second)
	s.Timing.Reconnect = 100 * time.Millisecond
	c, l, _ := s.Start(context.Background(), "b1")
	waitState(t, l, listening)
	c.Detach(l)
	time.Sleep(150 * time.Millisecond)
	if _, _, no := s.Resume("b1", "call-1", false); no == nil || no.Reason != RefuseConfirm {
		t.Fatalf("resume without confirmation: %+v", no)
	}
	select {
	case <-c.done:
		t.Fatal("a refused resume ended the call")
	default:
	}
	if _, l2, no := s.Resume("b1", "call-1", true); no != nil || l2 == nil {
		t.Fatalf("confirmed resume refused: %+v", no)
	}
}

func TestTheReturnWindowsAtTheBoundaries(t *testing.T) {
	now := time.Now()
	for _, c := range []struct {
		away    time.Duration
		confirm bool
		want    string
	}{
		{59 * time.Second, false, ""},
		{60 * time.Second, false, RefuseConfirm},
		{60 * time.Second, true, ""},
		{599 * time.Second, false, RefuseConfirm},
		{599 * time.Second, true, ""},
		{600 * time.Second, false, EndHoldExpired},
		{600 * time.Second, true, EndHoldExpired},
	} {
		call := &Call{ID: "c1", BotID: "b1", s: &Service{Timing: Timing{Hold: 10 * time.Minute, Reconnect: time.Minute}}, mic: newRing(), speaker: newRing()}
		call.held, call.heldAt = true, now.Add(-c.away)
		link, no := call.reattach(now, c.confirm)
		switch {
		case c.want == "" && (link == nil || no != nil):
			t.Fatalf("away %v confirm %v: %+v", c.away, c.confirm, no)
		case c.want != "" && (link != nil || no == nil || no.Reason != c.want):
			t.Fatalf("away %v confirm %v: link %v refusal %+v, want %s", c.away, c.confirm, link, no, c.want)
		}
	}
}

func TestHoldStatusIsReadOnlyAndReportsTheFields(t *testing.T) {
	s, _, _ := holdService(t, 2*time.Second)
	s.Timing.Reconnect = 100 * time.Millisecond
	c, l, _ := s.Start(context.Background(), "b1")
	waitState(t, l, listening)
	if st, ok := s.HoldStatus("b1", "call-1"); !ok || st.Held || st.HeldSeconds != 0 || st.RemainingSeconds != 0 || st.ConfirmationRequired || st.BotID != "b1" || st.CallID != "call-1" {
		t.Fatalf("live call: %+v %v", st, ok)
	}
	c.Detach(l)
	at := heldAtOf(c)
	st, ok := s.HoldStatus("b1", "call-1")
	if !ok || !st.Held || st.RemainingSeconds < 1 || st.RemainingSeconds > 2 || st.ConfirmationRequired {
		t.Fatalf("held: %+v %v", st, ok)
	}
	time.Sleep(150 * time.Millisecond)
	st, _ = s.HoldStatus("b1", "call-1")
	if !st.ConfirmationRequired || st.HeldSeconds != 0 {
		t.Fatalf("after the window: %+v", st)
	}
	if got := heldAtOf(c); !got.Equal(at) {
		t.Fatalf("a status query moved held_at from %v to %v", at, got)
	}
	if _, ok := s.HoldStatus("b1", "other"); ok {
		t.Fatal("status for another call")
	}
}

func TestAResumeAfterTheDeadlineIsRefused(t *testing.T) {
	c := &Call{ID: "c1", BotID: "b1", s: &Service{Timing: Timing{Hold: time.Second, Reconnect: time.Minute}}, mic: newRing(), speaker: newRing()}
	c.held, c.heldAt = true, time.Now().Add(-2*time.Second)
	link, no := c.reattach(time.Now(), true)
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

func TestAHeartbeatAfterAnAdmittedReturnPastTheDeadlineKeepsTheCall(t *testing.T) {
	s, _, _ := holdService(t, 150*time.Millisecond)
	s.Timing.Poll = time.Hour
	c, l, _ := s.Start(context.Background(), "b1")
	waitState(t, l, listening)
	c.Detach(l)
	_, l2, no := s.Resume("b1", "call-1", false)
	if no != nil {
		t.Fatalf("%+v", no)
	}
	time.Sleep(300 * time.Millisecond)
	c.Alive(l2)
	time.Sleep(50 * time.Millisecond)
	select {
	case <-c.done:
		t.Fatal("an admitted return was ended by a late heartbeat")
	default:
	}
	if c.isHeld() {
		t.Fatal("still held after the return was confirmed")
	}
}

func TestAMutedLegacyReturnIsNotEndedAndAProvenDropStartsAFreshWindow(t *testing.T) {
	s, _, _ := holdService(t, 400*time.Millisecond)
	c, l, _ := s.Start(context.Background(), "b1")
	waitState(t, l, listening)
	c.Detach(l)
	first := heldAtOf(c)
	_, l2, no := s.Resume("b1", "call-1", false)
	if no != nil {
		t.Fatalf("%+v", no)
	}
	c.Mute(context.Background(), l2, true)
	time.Sleep(600 * time.Millisecond)
	c.Mute(context.Background(), l2, false)
	c.Mic(l2, make([]byte, FrameBytes), time.Now())
	time.Sleep(50 * time.Millisecond)
	select {
	case <-c.done:
		t.Fatal("an admitted legacy return was ended by its first microphone frame")
	default:
	}
	if c.isHeld() {
		t.Fatal("still held after the first microphone frame")
	}
	time.Sleep(20 * time.Millisecond)
	before := time.Now()
	c.Detach(l2)
	if got := heldAtOf(c); !c.isHeld() || got.Before(before) || got.Equal(first) {
		t.Fatalf("held_at %v after a proven return dropped again, first was %v", got, first)
	}
}

func TestAnExplicitHoldAfterAnUnprovenReturnKeepsTheAwayStart(t *testing.T) {
	s, _, _ := holdService(t, 5*time.Second)
	c, l, _ := s.Start(context.Background(), "b1")
	waitState(t, l, listening)
	c.Detach(l)
	first := heldAtOf(c)
	time.Sleep(20 * time.Millisecond)
	_, l2, no := s.Resume("b1", "call-1", false)
	if no != nil {
		t.Fatalf("%+v", no)
	}
	c.Hold(l2)
	if got := heldAtOf(c); !got.Equal(first) {
		t.Fatalf("held_at moved from %v to %v", first, got)
	}
}

func TestAnExplicitHoldAfterAConfirmedReturnStartsANewWindow(t *testing.T) {
	s, _, _ := holdService(t, 5*time.Second)
	c, l, _ := s.Start(context.Background(), "b1")
	waitState(t, l, listening)
	c.Detach(l)
	first := heldAtOf(c)
	time.Sleep(20 * time.Millisecond)
	_, l2, no := s.Resume("b1", "call-1", false)
	if no != nil {
		t.Fatalf("%+v", no)
	}
	c.Alive(l2)
	time.Sleep(20 * time.Millisecond)
	before := time.Now()
	c.Hold(l2)
	if got := heldAtOf(c); got.Before(before) || got.Equal(first) {
		t.Fatalf("held_at %v after a confirmed return, first was %v", got, first)
	}
}

func TestTheHoldEventReportsHeldWithItsDeadline(t *testing.T) {
	s, _, _ := holdService(t, 2*time.Second)
	c, l, _ := s.Start(context.Background(), "b1")
	waitState(t, l, listening)
	c.Hold(l)
	if h := waitHoldEvent(t, l, true); h.HeldAt == "" || h.Deadline == "" {
		t.Fatalf("%+v", h)
	}
}

func TestASecondTabCannotTakeOverAnAttachedCall(t *testing.T) {
	s, _, _ := holdService(t, 5*time.Second)
	c, l, _ := s.Start(context.Background(), "b1")
	waitState(t, l, listening)
	if _, _, no := s.Resume("b1", "call-1", false); no == nil || no.Reason != RefuseAttached {
		t.Fatalf("%+v", no)
	}
	select {
	case <-l.Closed:
		t.Fatal("the attached tab was ended by a second resume")
	default:
	}
	if !s.HangUpCall("b1", "call-1") {
		t.Fatal("hangup by id must stay allowed from another tab")
	}
	if end := waitEnd(t, l); end.Reason != EndHangup {
		t.Fatalf("%+v", end)
	}
	_ = c
}

func TestTheStatusReportsTheMuteStateWhileHeldToo(t *testing.T) {
	s, _, _ := holdService(t, 5*time.Second)
	c, l, _ := s.Start(context.Background(), "b1")
	waitState(t, l, listening)
	c.Mute(context.Background(), l, true)
	c.Hold(l)
	if st, _ := s.HoldStatus("b1", "call-1"); !st.Muted || !st.Held {
		t.Fatalf("%+v", st)
	}
	_, l2, _ := s.Resume("b1", "call-1", false)
	c.Mute(context.Background(), l2, false)
	if st, _ := s.HoldStatus("b1", "call-1"); st.Muted {
		t.Fatalf("%+v", st)
	}
}

func TestAMutedLegacyPageThatResumesIsNotLeftHeld(t *testing.T) {
	s, _, _ := holdService(t, 400*time.Millisecond)
	c, l, no := s.Start(context.Background(), "b1")
	if no != nil {
		t.Fatal(no)
	}
	waitState(t, l, listening)
	c.Mute(context.Background(), l, true)
	c.Detach(l)
	_, l2, no := s.Resume("b1", "call-1", false)
	if no != nil {
		t.Fatalf("%+v", no)
	}
	if c.isHeld() {
		t.Fatal("a legacy page that resumed while muted was left held")
	}
	if h := waitHoldEvent(t, l2, false); h.CallID != "call-1" {
		t.Fatalf("%+v", h)
	}
	frame := make([]byte, FrameBytes)
	frame[0] = 1
	c.speaker.push(frame)
	if got, ok := c.Speaker(); !ok || got[0] != 1 {
		t.Fatal("bot audio did not reach the resumed link")
	}
	time.Sleep(600 * time.Millisecond)
	select {
	case <-c.done:
		t.Fatal("the resumed call ended at the hold deadline")
	default:
	}
	if st, ok := s.HoldStatus("b1", "call-1"); !ok || st.Held {
		t.Fatalf("status after resume: %+v %v", st, ok)
	}
}

func TestADetachAfterAResumeKeepsTheFirstAwayStart(t *testing.T) {
	s, _, _ := holdService(t, 5*time.Second)
	c, l, _ := s.Start(context.Background(), "b1")
	waitState(t, l, listening)
	c.Detach(l)
	first := heldAtOf(c)
	time.Sleep(20 * time.Millisecond)
	_, l2, no := s.Resume("b1", "call-1", false)
	if no != nil {
		t.Fatalf("%+v", no)
	}
	c.Detach(l2)
	if got := heldAtOf(c); !got.Equal(first) {
		t.Fatalf("held_at moved from %v to %v", first, got)
	}
}
