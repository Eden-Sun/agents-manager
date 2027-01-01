package voicecall

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/voicecall/introline"
)

type orderTalk struct{ took chan string }

func (o *orderTalk) Started(context.Context, string, string, string, time.Time) {}
func (o *orderTalk) Ended(string, time.Time)                                    { o.took <- "ended"; close(o.took) }
func (o *orderTalk) Cued(_, _ string, _, _ time.Time, cut int) {
	if cut > 0 {
		o.took <- "cut"
	}
}

func TestACallThatEndsUnderTheCueStillRecordsIt(t *testing.T) {
	s, _ := newService(newBots())
	talk := &orderTalk{took: make(chan string, 4)}
	s.Talk = talk
	slot, _ := s.ReserveMeeting()
	defer slot.Release()
	c, l, no := slot.Start(t.Context(), "b1", MeetingCall{Name: "x"})
	if no != nil {
		t.Fatal(no)
	}
	waitState(t, l, listening)
	c.Listen(true)
	var done <-chan CueEnd
	eventually(t, "refused", func() (ok bool) {
		done, ok = c.Cue(introline.Sharing, sentence(200))
		return ok
	})
	eventually(t, "not played", func() bool {
		c.mu.Lock()
		defer c.mu.Unlock()
		return len(c.cue.frames) < 195
	})
	c.End(EndHangup, "")
	<-c.done
	var got []string
	for what := range talk.took {
		got = append(got, what)
	}
	if !slices.Equal(got, []string{"cut", "ended"}) {
		t.Fatal(got)
	}
	if end := <-done; end != CueCancelled {
		t.Fatal(end)
	}
}
