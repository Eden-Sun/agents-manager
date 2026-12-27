package voicecall

import (
	"context"
	"os"
	"testing"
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

func TestRestartDoesNotExtendTheHangUpDeadline(t *testing.T) {
	a := &ALSA{Dir: t.TempDir()}
	b := newBots()
	b.line = "✔ Call · listening"
	s, _ := newService(b)
	s.Timing.RetryFor = -time.Second
	s.PrepareRecovery(a)(t.Context())
	s.doubt(Owner{"b1", "r1"})
	if _, err := os.Stat(a.path(pendingFile)); err != nil {
		t.Fatal(err)
	}
	next, _ := newService(b)
	next.Timing.RetryFor = time.Minute
	next.PrepareRecovery(a)(t.Context())
	if next.isUnsure() || presses(b) != 0 {
		t.Fatal("expired recovery hung up a later call")
	}
	if _, err := os.Stat(a.path(pendingFile)); !os.IsNotExist(err) {
		t.Fatal("expired record left behind", err)
	}
}
