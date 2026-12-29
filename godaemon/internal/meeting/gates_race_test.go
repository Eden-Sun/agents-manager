package meeting

import (
	"testing"
	"time"
)

const gatesWait = 10 * time.Second

func gatesSend(t *testing.T, ch chan<- PageState) {
	t.Helper()
	select {
	case ch <- PageState{}:
	case <-time.After(gatesWait):
		t.Fatal("the page watcher did not take the change")
	}
}

func gatesWaitClosed(t *testing.T, ch <-chan struct{}, what string) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(gatesWait):
		t.Fatalf("timed out waiting for %s", what)
	}
}

func gatesWaitErr(t *testing.T, ch <-chan error, what string) error {
	t.Helper()
	select {
	case err := <-ch:
		return err
	case <-time.After(gatesWait):
		t.Fatalf("timed out waiting for %s", what)
		return nil
	}
}

func TestAPageEventDuringAPressKeepsTheChosenMode(t *testing.T) {
	s, f := setup(t)
	if _, err := s.Start(t.Context(), "bot", testLink, marker); err != nil {
		t.Fatal(err)
	}
	for end := time.Now().Add(30 * time.Second); s.Current().State != InMeeting; time.Sleep(time.Millisecond) {
		if time.Now().After(end) {
			t.Fatal(s.Current())
		}
	}
	defer func() {
		_, _ = s.Leave()
		gatesWaitClosed(t, s.current.done, "the session to end")
	}()
	for _, mode := range []string{SpeakCalled, SpeakFree, SpeakOff, SpeakCalled} {
		reading, resume := make(chan struct{}), make(chan struct{})
		hold := func() { close(reading); <-resume }
		f.reading.Store(&hold)
		gatesSend(t, f.changes)
		gatesWaitClosed(t, reading, "the page event to be read")
		pressed := make(chan error, 1)
		go func() {
			_, err := s.press(true, mode)
			pressed <- err
		}()
		select {
		case err := <-pressed:
			t.Fatal("a press overtook the page event", err)
		case <-time.After(50 * time.Millisecond):
		}
		close(resume)
		if err := gatesWaitErr(t, pressed, "the press to finish"); err != nil {
			t.Fatal(err)
		}
		done := make(chan struct{})
		after := func() { close(done) }
		f.reading.Store(&after)
		gatesSend(t, f.changes)
		gatesWaitClosed(t, done, "the page event to be re-read")
		r := s.current
		r.gateMu.Lock()
		v := s.Current()
		r.gateMu.Unlock()
		if v.Speak != mode || !v.Listen {
			t.Fatalf("speak %q after choosing %q", v.Speak, mode)
		}
	}
}
