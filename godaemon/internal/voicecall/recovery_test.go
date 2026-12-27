package voicecall

import (
	"context"
	"os"
	"testing"
	"testing/synctest"
	"time"
)

func TestUnconfirmedHangUpSurvivesDeviceCloseAndRestart(t *testing.T) {
	a := &ALSA{Dir: t.TempDir()}
	b := newBots()
	b.noHangUp = true
	s, audio := newService(b)
	s.Timing.Retry, s.Timing.RetryFor = time.Second, time.Minute
	s.PrepareRecovery(a)(t.Context())
	c, l, no := s.Start(t.Context(), "b1")
	if no != nil {
		t.Fatal(no)
	}
	waitState(t, l, listening)
	c.EndFrom(l, EndHangup)
	<-c.done
	s.Shutdown(time.Second)
	if !audio.dev.closed {
		t.Fatal("audio stayed open")
	}
	before := presses(b)
	b.set(func(b *fakeBots) { b.noHangUp = false })
	next, _ := newService(b)
	next.Timing.Retry, next.Timing.RetryFor = 10*time.Millisecond, time.Minute
	next.PrepareRecovery(&ALSA{Dir: a.Dir})(t.Context())
	if presses(b) != before+1 || b.shown() {
		t.Fatal("restart forgot the unconfirmed call")
	}
	for end := time.Now().Add(time.Second); next.isUnsure(); time.Sleep(time.Millisecond) {
		if time.Now().After(end) {
			t.Fatal("restart never confirmed the hang-up")
		}
	}
	if _, err := os.Stat(a.path(pendingFile)); !os.IsNotExist(err) {
		t.Fatal("confirmed call still recorded", err)
	}
}

func TestAdmissionWaitsForStartupRecovery(t *testing.T) {
	a := &ALSA{Dir: t.TempDir()}
	if err := a.record(Owner{"b1", "r1"}); err != nil {
		t.Fatal(err)
	}
	b := newBots()
	s, _ := newService(b)
	s.Timing.RetryFor = time.Minute
	recoverCall := s.PrepareRecovery(a)
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Millisecond)
	defer cancel()
	if c, _, no := s.Start(ctx, "b1"); no == nil || no.Reason != RefuseEnding || ctx.Err() == nil {
		if c != nil {
			c.End(EndHangup, "")
			<-c.done
		}
		t.Fatal("admitted or refused before startup recovery finished", no)
	}
	s.Timing.Start = 20 * time.Millisecond
	if _, _, no := s.Start(t.Context(), "b1"); no == nil || no.Reason != RefuseEnding {
		t.Fatal("missing recovery timeout", no)
	}
	s.Timing.Start = time.Second
	go func() { time.Sleep(20 * time.Millisecond); recoverCall(t.Context()) }()
	c, l, no := s.Start(t.Context(), "b1")
	if no != nil {
		t.Fatal(no)
	}
	defer func() { c.End(EndHangup, ""); <-c.done }()
	waitState(t, l, listening)
	if presses(b) != 0 || !b.shown() {
		t.Fatal("recovery hung up the new call")
	}
	if _, err := os.Stat(a.path(ownerFile)); !os.IsNotExist(err) {
		t.Fatal("old record left behind", err)
	}
}

func TestExpiredRecoveryChecksTheSameRunOnce(t *testing.T) {
	for _, tc := range []struct {
		name, run string
		seen      bool
		want      int
	}{
		{"same run", "r1", false, 1}, {"later call", "r1", true, 0}, {"other run", "r2", false, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a := &ALSA{Dir: t.TempDir()}
			b := newBots()
			b.run, b.line, b.noHangUp = tc.run, "✔ Call · listening", true
			s, _ := newService(b)
			s.records = a
			s.unsure = &doubted{Owner: Owner{"b1", "r1"}, Until: time.Now().Add(-time.Minute), SeenWithout: tc.seen}
			s.savePending()
			if _, err := os.Stat(a.path(pendingFile)); err != nil {
				t.Fatal(err)
			}
			next, _ := newService(b)
			next.Timing = DefaultTiming()
			next.PrepareRecovery(a)(t.Context())
			if next.isUnsure() || presses(b) != tc.want {
				t.Fatal("wrong final attempt", b.sent())
			}
			if _, err := os.Stat(a.path(pendingFile)); !os.IsNotExist(err) {
				t.Fatal("expired record left behind", err)
			}
		})
	}
}

func TestStartupKeepsFiveHangUpAttempts(t *testing.T) {
	a := &ALSA{Dir: t.TempDir()}
	if err := a.record(Owner{"b1", "r1"}); err != nil {
		t.Fatal(err)
	}
	synctest.Test(t, func(t *testing.T) {
		b := newBots()
		b.line, b.noHangUp = "✔ Call · listening", true
		s, _ := newService(b)
		s.Timing = DefaultTiming()
		s.PrepareRecovery(a)(t.Context())
		for n := 1; n <= 5; n++ {
			synctest.Wait()
			if presses(b) != n {
				t.Fatalf("wanted %d attempts, got %v", n, b.sent())
			}
			time.Sleep(2 * time.Second)
		}
		s.Shutdown(time.Second)
		time.Sleep(s.Timing.Retry)
	})
}

type pausedRecoveryBots struct {
	*fakeBots
	entered, release chan struct{}
}

func (b pausedRecoveryBots) Bot(ctx context.Context, id string) (Bot, error) {
	close(b.entered)
	select {
	case <-b.release:
		return b.fakeBots.Bot(ctx, id)
	case <-ctx.Done():
		return Bot{}, ctx.Err()
	}
}

func TestShutdownDuringStartupRecovery(t *testing.T) {
	a := &ALSA{Dir: t.TempDir()}
	if err := a.record(Owner{"b1", "r1"}); err != nil {
		t.Fatal(err)
	}
	b := pausedRecoveryBots{newBots(), make(chan struct{}), make(chan struct{})}
	b.line = "✔ Call · listening"
	s, _ := newService(b.fakeBots)
	s.Bots = b
	s.Timing = DefaultTiming()
	recoverCall := s.PrepareRecovery(a)
	go recoverCall(t.Context())
	select {
	case <-b.entered:
	case <-time.After(time.Second):
		t.Fatal("recovery never began")
	}
	s.Shutdown(time.Second)
	close(b.release)
	select {
	case <-s.recovering:
	case <-time.After(time.Second):
		t.Fatal("recovery did not finish")
	}
	if presses(b.fakeBots) != 0 || !s.isUnsure() {
		t.Fatal("shutdown lost or pressed the pending hang-up")
	}
	if _, err := os.Stat(a.path(pendingFile)); err != nil {
		t.Fatal(err)
	}
}
