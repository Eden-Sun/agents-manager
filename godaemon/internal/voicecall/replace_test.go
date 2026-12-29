package voicecall

import (
	"context"
	"sync"
	"testing"
	"time"
)

func sequentialIDs(s *Service, ids ...string) {
	var mu sync.Mutex
	s.NewID = func() string {
		mu.Lock()
		defer mu.Unlock()
		id := ids[0]
		ids = ids[1:]
		return id
	}
}

func countKey(b *fakeBots, key string) int {
	n := 0
	for _, k := range b.sent() {
		if k == key {
			n++
		}
	}
	return n
}

func parkedHeldCall(s *Service, id string) *Call {
	return &Call{
		ID: id, BotID: "b1", s: s, cancel: func() {}, endc: make(chan ending, 1), done: make(chan struct{}),
		mic: newRing(), speaker: newRing(), held: true, heldAt: time.Now(),
	}
}

func linkClosed(l *Link) bool {
	select {
	case <-l.Closed:
		return true
	default:
		return false
	}
}

func TestAHeldCallIsReplacedAndEndedAsReplaced(t *testing.T) {
	b := newBots()
	s, _ := newService(b)
	sequentialIDs(s, "call-1", "call-2")
	old, l, no := s.Start(t.Context(), "b1")
	if no != nil {
		t.Fatal(no)
	}
	waitState(t, l, listening)
	old.Detach(l)
	if !old.isHeld() {
		t.Fatal("the call did not go on hold")
	}
	fresh, l2, no := s.Start(t.Context(), "b1")
	if no != nil {
		t.Fatalf("start after a held call refused: %+v", no)
	}
	if fresh.ID != "call-2" {
		t.Fatalf("new call id %q", fresh.ID)
	}
	<-old.done
	if got := old.endReason(); got != EndReplaced {
		t.Fatalf("old call ended as %q, want %q", got, EndReplaced)
	}
	if n := countKey(b, "ctrl+x h"); n != 1 {
		t.Fatalf("hang-up keys sent %d times, want 1", n)
	}
	waitState(t, l2, listening)
	if n := countKey(b, "ctrl+x h"); n != 1 {
		t.Fatalf("hang-up keys sent %d times after the new call, want 1", n)
	}
	if _, ok := s.HoldStatus("b1", "call-1"); ok {
		t.Fatal("the replaced call is still reported")
	}
	fresh.EndFrom(l2, EndHangup)
	waitEnd(t, l2)
}

func TestAResumeOfTheReplacedCallIsGoneAfterAndDuring(t *testing.T) {
	b := newBots()
	s, _ := newService(b)
	sequentialIDs(s, "call-1", "call-2")
	old, l, _ := s.Start(t.Context(), "b1")
	waitState(t, l, listening)
	old.Detach(l)
	fresh, l2, no := s.Start(t.Context(), "b1")
	if no != nil {
		t.Fatal(no)
	}
	if _, _, no := s.Resume("b1", "call-1", false); no == nil || no.Reason != RefuseGone {
		t.Fatalf("resume of the replaced call = %+v, want call_gone", no)
	}
	waitState(t, l2, listening)
	fresh.EndFrom(l2, EndHangup)
	waitEnd(t, l2)
}

func TestAResumeDuringTheReplacementIsGone(t *testing.T) {
	s, _ := newService(newBots())
	prev := parkedHeldCall(s, "call-1")
	s.current = prev
	done := make(chan *Refusal, 1)
	go func() {
		_, _, no := s.Start(t.Context(), "b1")
		done <- no
	}()
	deadline := time.Now().Add(2 * time.Second)
	for {
		prev.mu.Lock()
		marked := prev.replacing
		prev.mu.Unlock()
		if marked {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the replacement never began")
		}
		time.Sleep(time.Millisecond)
	}
	if _, _, no := s.Resume("b1", "call-1", false); no == nil || no.Reason != RefuseGone {
		t.Fatalf("resume during the replacement = %+v, want call_gone", no)
	}
	if no := <-done; no == nil || no.Reason != RefuseEnding {
		t.Fatalf("start that could not finish = %+v, want call_ending", no)
	}
}

func TestAnAttachedCallIsNotReplacedAndGoesOn(t *testing.T) {
	b := newBots()
	s, _ := newService(b)
	sequentialIDs(s, "call-1", "call-2")
	c, l, _ := s.Start(t.Context(), "b1")
	waitState(t, l, listening)
	if _, _, no := s.Start(t.Context(), "b1"); no == nil || no.Reason != RefuseBusy {
		t.Fatalf("start while attached = %+v, want call_busy", no)
	}
	if linkClosed(l) || c.endReason() != "" {
		t.Fatal("the running call was touched")
	}
	if n := countKey(b, "ctrl+x h"); n != 0 {
		t.Fatalf("hang-up keys sent %d times, want 0", n)
	}
	c.EndFrom(l, EndHangup)
	waitEnd(t, l)
}

func TestAHeldCallNeverMakesRoomForAMeeting(t *testing.T) {
	s, _ := newService(newBots())
	sequentialIDs(s, "call-1")
	c, l, _ := s.Start(t.Context(), "b1")
	waitState(t, l, listening)
	c.Detach(l)
	if _, ok := s.ReserveMeeting(); ok {
		t.Fatal("a meeting reserved on top of a held call")
	}
	if _, ok := s.ReserveMeetingFor(t.Context(), "b1"); ok {
		t.Fatal("a meeting reserved for the bot with a held call")
	}
	if _, ok := s.ReserveMeetingFor(t.Context(), "b2"); ok {
		t.Fatal("a meeting reserved for another bot over a held call")
	}
	if c.endReason() != "" {
		t.Fatal("the held call was ended")
	}
}

func TestAMeetingIsNeverReplacedByAStart(t *testing.T) {
	s, _ := newService(newBots())
	slot, ok := s.ReserveMeeting()
	if !ok {
		t.Fatal("busy")
	}
	m, ml, no := slot.Start(t.Context(), "b1", MeetingCall{})
	if no != nil {
		t.Fatal(no)
	}
	waitState(t, ml, listening)
	if _, _, no := s.Start(t.Context(), "b1"); no == nil || no.Reason != RefuseBusy {
		t.Fatalf("start during a meeting = %+v, want call_busy", no)
	}
	if linkClosed(ml) || m.endReason() != "" {
		t.Fatal("the meeting was touched")
	}
	m.EndFrom(ml, EndHangup)
	waitEnd(t, ml)
}

func TestAHeldCallOfAnotherBotIsReplacedAndEndedAsReplaced(t *testing.T) {
	s, _ := newService(newBots())
	sequentialIDs(s, "call-1", "call-2")
	old, l, _ := s.Start(t.Context(), "b1")
	waitState(t, l, listening)
	old.Detach(l)
	fresh, l2, no := s.Start(t.Context(), "b2")
	if no != nil {
		t.Fatalf("start for another bot after a held call refused: %+v", no)
	}
	if fresh.ID != "call-2" {
		t.Fatalf("new call id %q", fresh.ID)
	}
	<-old.done
	if got := old.endReason(); got != EndReplaced {
		t.Fatalf("old call ended as %q, want %q", got, EndReplaced)
	}
	waitState(t, l2, listening)
	if _, _, no := s.Resume("b1", "call-1", false); no == nil || no.Reason != RefuseGone {
		t.Fatalf("resume of the other bot's replaced call = %+v, want call_gone", no)
	}
	fresh.EndFrom(l2, EndHangup)
	waitEnd(t, l2)
}

func TestAnAttachedCallOfAnotherBotIsNotReplacedAndGoesOn(t *testing.T) {
	b := newBots()
	s, _ := newService(b)
	sequentialIDs(s, "call-1", "call-2")
	c, l, _ := s.Start(t.Context(), "b1")
	waitState(t, l, listening)
	if _, _, no := s.Start(t.Context(), "b2"); no == nil || no.Reason != RefuseBusy {
		t.Fatalf("start for another bot while attached = %+v, want call_busy", no)
	}
	if linkClosed(l) || c.endReason() != "" {
		t.Fatal("the running call was touched")
	}
	if n := countKey(b, "ctrl+x h"); n != 0 {
		t.Fatalf("hang-up keys sent %d times, want 0", n)
	}
	c.EndFrom(l, EndHangup)
	waitEnd(t, l)
}

func TestAHeldCallOfAnotherBotThatIsTooSlowRefusesWithCallEnding(t *testing.T) {
	s, _ := newService(newBots())
	s.Timing.Hold = time.Hour
	prev := parkedHeldCall(s, "call-1")
	s.current = prev
	if _, _, no := s.Start(t.Context(), "b2"); no == nil || no.Reason != RefuseEnding {
		t.Fatalf("start for another bot over a call that never ends = %+v, want call_ending", no)
	}
	if s.current != prev {
		t.Fatal("a call was started on top of a call that never ended")
	}
	prev.mu.Lock()
	marked := prev.replacing
	prev.mu.Unlock()
	if !marked {
		t.Fatal("the old call was never asked to end")
	}
}

func TestTwoStartsOfDifferentBotsOverOneHeldCallMakeOneCall(t *testing.T) {
	s, _ := newService(newBots())
	sequentialIDs(s, "call-1", "call-2", "call-3")
	c, l, _ := s.Start(t.Context(), "b1")
	waitState(t, l, listening)
	c.Detach(l)

	var wg sync.WaitGroup
	var mu sync.Mutex
	var winners []*Link
	var refusals []string
	gate := make(chan struct{})
	for _, bot := range []string{"b2", "b3"} {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-gate
			_, l, no := s.Start(context.Background(), bot)
			mu.Lock()
			defer mu.Unlock()
			if no == nil {
				winners = append(winners, l)
				return
			}
			refusals = append(refusals, no.Reason)
		}()
	}
	close(gate)
	wg.Wait()
	if len(winners) != 1 {
		t.Fatalf("%d starts won the held call, want 1 (refusals %v)", len(winners), refusals)
	}
	for _, r := range refusals {
		if r != RefuseBusy && r != RefuseEnding {
			t.Fatalf("loser refused with %q, want call_busy or call_ending", r)
		}
	}
	waitState(t, winners[0], listening)
	s.HangUp("b2")
	s.HangUp("b3")
	waitEnd(t, winners[0])
}

func TestResumeWinsTheLockAndTheStartIsRefused(t *testing.T) {
	s, _ := newService(newBots())
	sequentialIDs(s, "call-1", "call-2")
	c, l, _ := s.Start(t.Context(), "b1")
	waitState(t, l, listening)
	c.Detach(l)
	_, l2, no := s.Resume("b1", "call-1", false)
	if no != nil {
		t.Fatalf("resume refused: %+v", no)
	}
	if _, _, busy := s.Start(t.Context(), "b1"); busy == nil || busy.Reason != RefuseBusy {
		t.Fatalf("start after resume = %+v, want call_busy", busy)
	}
	if c.endReason() != "" || linkClosed(l2) {
		t.Fatal("the resumed call was replaced")
	}
	c.EndFrom(l2, EndHangup)
	waitEnd(t, l2)
}

func TestAFinishThatIsTooSlowRefusesWithCallEnding(t *testing.T) {
	s, _ := newService(newBots())
	prev := parkedHeldCall(s, "call-1")
	s.current = prev
	if _, _, no := s.Start(t.Context(), "b1"); no == nil || no.Reason != RefuseEnding {
		t.Fatalf("slow finish = %+v, want call_ending", no)
	}
	s.mu.Lock()
	cur := s.current
	s.mu.Unlock()
	if cur != prev {
		t.Fatal("a new call was started on top of the old one")
	}
}

func TestACancelledReplacementRefusesWithCallEnding(t *testing.T) {
	s, _ := newService(newBots())
	s.current = parkedHeldCall(s, "call-1")
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, _, no := s.Start(ctx, "b1"); no == nil || no.Reason != RefuseEnding {
		t.Fatalf("cancelled replacement = %+v, want call_ending", no)
	}
}

func TestTheHangUpOfAReplacedHeldCallGoesOnlyToItsOwnBot(t *testing.T) {
	bots := newMultiBots("bot-a", "bot-b")
	hosts := map[string]string{"bot-a": "host-a", "bot-b": "host-a"}
	p, _ := fastPool(bots, hosts)
	c1, l1, no := p.Start(context.Background(), "bot-a")
	if no != nil {
		t.Fatalf("initial start refused: %+v", no)
	}
	waitForState(t, l1, StateListening)
	c1.Detach(l1)
	c2, l2, no := p.Start(context.Background(), "bot-b")
	if no != nil {
		t.Fatalf("start for another bot refused: %+v", no)
	}
	waitForState(t, l2, StateListening)
	<-c1.done
	if got := c1.endReason(); got != EndReplaced {
		t.Fatalf("old call ended as %q, want %q", got, EndReplaced)
	}
	a, err := bots.get("bot-a")
	if err != nil {
		t.Fatal(err)
	}
	b, err := bots.get("bot-b")
	if err != nil {
		t.Fatal(err)
	}
	if n := countKey(a, "ctrl+x h"); n != 1 {
		t.Fatalf("the replaced bot got %d hang-up sequences, want 1", n)
	}
	if n := countKey(b, "ctrl+x h"); n != 0 {
		t.Fatalf("the new bot got %d hang-up sequences, want 0", n)
	}
	c2.EndFrom(l2, EndHangup)
	waitEnd(t, l2)
}

func TestTwoParallelStartsOfAHeldBotMakeOneCall(t *testing.T) {
	bots := newMultiBots("bot-a")
	hosts := map[string]string{"bot-a": "host-a"}
	p, _ := fastPool(bots, hosts)
	c1, l1, no := p.Start(context.Background(), "bot-a")
	if no != nil {
		t.Fatalf("initial start refused: %+v", no)
	}
	waitForState(t, l1, StateListening)
	c1.Detach(l1)

	const workers = 2
	var wg sync.WaitGroup
	var mu sync.Mutex
	won := 0
	gate := make(chan struct{})
	for range workers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-gate
			if _, _, no := p.Start(context.Background(), "bot-a"); no == nil {
				mu.Lock()
				won++
				mu.Unlock()
			}
		}()
	}
	close(gate)
	wg.Wait()
	if won != 1 {
		t.Fatalf("%d starts succeeded, want exactly 1", won)
	}
}

func TestAfterATimedOutReplacementTheNextStartWaitsAgainAndStarts(t *testing.T) {
	s, _ := newService(newBots())
	sequentialIDs(s, "call-2", "call-3")
	prev := parkedHeldCall(s, "call-1")
	s.current = prev
	if _, _, no := s.Start(t.Context(), "b1"); no == nil || no.Reason != RefuseEnding {
		t.Fatalf("first start = %+v, want call_ending", no)
	}
	prev.finish(ending{reason: EndReplaced})
	fresh, l, no := s.Start(t.Context(), "b1")
	if no != nil {
		t.Fatalf("start after the old call finished = %+v", no)
	}
	if fresh.ID != "call-3" {
		t.Fatalf("new call id %q", fresh.ID)
	}
	waitState(t, l, listening)
	fresh.EndFrom(l, EndHangup)
	waitEnd(t, l)
}

func TestWhileTheOldCallStillHangsTheNextStartAnswersCallEndingNotBusy(t *testing.T) {
	s, _ := newService(newBots())
	sequentialIDs(s, "call-2", "call-3")
	prev := parkedHeldCall(s, "call-1")
	s.current = prev
	if _, _, no := s.Start(t.Context(), "b1"); no == nil || no.Reason != RefuseEnding {
		t.Fatalf("first start = %+v, want call_ending", no)
	}
	if _, _, no := s.Start(t.Context(), "b1"); no == nil || no.Reason != RefuseEnding {
		t.Fatalf("second start while the old call still hangs = %+v, want call_ending", no)
	}
	s.mu.Lock()
	cur := s.current
	s.mu.Unlock()
	if cur != prev {
		t.Fatal("a new call was started on top of the old one")
	}
}
