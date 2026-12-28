package voicecall

import (
	"slices"
	"testing"
	"time"
)

func stuckCall(t *testing.T) (*Service, *fakeBots) {
	t.Helper()
	b := newBots()
	b.noHangUp = true
	s, _ := newService(b)
	s.Timing.Retry, s.Timing.RetryFor = 40*time.Millisecond, 400*time.Millisecond
	c, l, no := s.Start(t.Context(), "b1")
	if no != nil {
		t.Fatal(no)
	}
	waitState(t, l, listening)
	c.EndFrom(l, EndHangup)
	waitEnd(t, l)
	<-c.done
	return s, b
}

func (s *Service) isUnsure() bool { s.mu.Lock(); defer s.mu.Unlock(); return s.unsure != nil }

func presses(b *fakeBots) int {
	n := 0
	for _, k := range b.sent() {
		if k == "ctrl+x h" {
			n++
		}
	}
	return n
}

func TestACallNotSeenToEndIsClosedInTheBackground(t *testing.T) {
	s, b := stuckCall(t)
	if !s.isUnsure() {
		t.Fatal("not in doubt")
	}
	b.set(func(b *fakeBots) { b.noHangUp = false })
	for end := time.Now().Add(2 * time.Second); s.isUnsure() || b.shown(); time.Sleep(time.Millisecond) {
		if time.Now().After(end) {
			t.Fatal("still open")
		}
	}
	n := presses(b)
	b.set(func(b *fakeBots) { b.line = "✔ Call · listening" })
	time.Sleep(100 * time.Millisecond)
	if presses(b) != n {
		t.Error("hung up a later call")
	}
}

func TestTheBackgroundHangUpKnowsItsLimits(t *testing.T) {
	t.Run("a call that is seen again after a check without one", func(t *testing.T) {
		s, b := stuckCall(t)
		b.set(func(b *fakeBots) { b.line = "" })
		n := len(b.sent())
		time.Sleep(60 * time.Millisecond)
		b.set(func(b *fakeBots) { b.line, b.noHangUp = "✔ Call · listening", false })
		time.Sleep(200 * time.Millisecond)
		if len(b.sent()) != n || !b.shown() || !s.isUnsure() {
			t.Error("another call was hung up", b.sent())
		}
	})
	t.Run("a second refused call does not forget that check", func(t *testing.T) {
		s, b := stuckCall(t)
		b.set(func(b *fakeBots) { b.line = "" })
		n := len(b.sent())
		time.Sleep(60 * time.Millisecond)
		b.set(func(b *fakeBots) { b.line, b.noHangUp = "✔ Call · listening", false })
		s.doubt(Owner{BotID: "b1", RunID: "r1"})
		s.settleLater()
		time.Sleep(200 * time.Millisecond)
		if len(b.sent()) != n || !b.shown() {
			t.Error("another call was hung up", b.sent())
		}
	})
	t.Run("one retry at a time", func(t *testing.T) {
		s, b := stuckCall(t)
		for range 5 {
			s.settleLater()
		}
		n := presses(b)
		time.Sleep(200 * time.Millisecond)
		if more := presses(b) - n; more < 2 || more > 6 {
			t.Error(more, "presses")
		}
	})
	t.Run("two checks without a call", func(t *testing.T) {
		s, b := stuckCall(t)
		b.set(func(b *fakeBots) { b.line = "" })
		n := len(b.sent())
		time.Sleep(150 * time.Millisecond)
		if len(b.sent()) != n || s.isUnsure() {
			t.Error("not settled", b.sent())
		}
	})
	t.Run("the time is over", func(t *testing.T) {
		s, b := stuckCall(t)
		time.Sleep(500 * time.Millisecond)
		n := presses(b)
		time.Sleep(150 * time.Millisecond)
		if n < 3 || presses(b) != n || !s.isUnsure() {
			t.Error(n, presses(b))
		}
	})
	t.Run("the bot is gone", func(t *testing.T) {
		s, b := stuckCall(t)
		n := presses(b)
		b.set(func(b *fakeBots) { b.run = "r2" })
		time.Sleep(100 * time.Millisecond)
		if presses(b) != n || s.isUnsure() {
			t.Error("keys for another run")
		}
	})
	t.Run("a new call", func(t *testing.T) {
		s, b := stuckCall(t)
		b.set(func(b *fakeBots) { b.noHangUp = false })
		c, l, no := s.Start(t.Context(), "b1")
		if no != nil {
			t.Fatal(no)
		}
		defer func() { c.End(EndHangup, ""); <-c.done }()
		if end := waitEnd(t, l); end.Reason != RefuseEnding {
			t.Fatal(end)
		}
		<-c.done
		c, l, no = s.Start(t.Context(), "b1")
		if no != nil {
			t.Fatal(no)
		}
		waitState(t, l, listening)
		n := presses(b)
		time.Sleep(200 * time.Millisecond)
		if presses(b) != n || !b.shown() {
			t.Error("the new call was hung up", b.sent())
		}
	})
}

func TestADaemonThatStopsNoLongerHangsUp(t *testing.T) {
	s, b := stuckCall(t)
	s.Shutdown(time.Second)
	before := slices.Clone(b.sent())
	time.Sleep(100 * time.Millisecond)
	if !slices.Equal(before, b.sent()) {
		t.Error("pressed after the stop")
	}
}
