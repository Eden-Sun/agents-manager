package meeting

import (
	"testing"
	"time"
)

func TestAPageEventDuringAPressKeepsTheChosenMode(t *testing.T) {
	s, f := setup(t)
	if _, err := s.Start(t.Context(), "bot", testLink, marker, "terms"); err != nil {
		t.Fatal(err)
	}
	for end := time.Now().Add(5 * time.Second); s.Current().State != InMeeting; time.Sleep(time.Millisecond) {
		if time.Now().After(end) {
			t.Fatal(s.Current())
		}
	}
	defer func() {
		_, _ = s.Leave()
		<-s.current.done
	}()
	for _, mode := range []string{SpeakCalled, SpeakFree, SpeakOff, SpeakCalled} {
		reading, resume := make(chan struct{}), make(chan struct{})
		hold := func() { close(reading); <-resume }
		f.reading.Store(&hold)
		f.changes <- PageState{}
		<-reading
		pressed := make(chan error, 1)
		go func() {
			_, err := s.Gates(true, mode)
			pressed <- err
		}()
		select {
		case err := <-pressed:
			t.Fatal("a press overtook the page event", err)
		case <-time.After(50 * time.Millisecond):
		}
		close(resume)
		if err := <-pressed; err != nil {
			t.Fatal(err)
		}
		done := make(chan struct{})
		after := func() { close(done) }
		f.reading.Store(&after)
		f.changes <- PageState{}
		<-done
		r := s.current
		r.gateMu.Lock()
		v := s.Current()
		r.gateMu.Unlock()
		if v.Speak != mode || !v.Listen {
			t.Fatalf("speak %q after choosing %q", v.Speak, mode)
		}
	}
}
