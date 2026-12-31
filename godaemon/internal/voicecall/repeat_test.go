package voicecall

import (
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/voicecall/introline"
)

func TestTheRepeatCueIsPlayedOnceAndRecognisedOnce(t *testing.T) {
	c := &Call{s: &Service{}, meeting: &MeetingCall{Name: "x"}}
	done, ok := c.Repeat([][]byte{{1}, {2}})
	if !ok {
		t.Fatal("refused")
	}
	if _, ok := c.Repeat([][]byte{{1}}); ok {
		t.Fatal("two at once")
	}
	c.introFrame()
	select {
	case <-done:
		t.Fatal("done early")
	default:
	}
	c.introFrame()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("never done")
	}
	if !introline.IsRepeat("请把你刚才的回答再说一次") || introline.IsRepeat("請再說一次") {
		t.Fatal("recognition")
	}
	if !c.takeRepeatLocked(introline.Repeat) || c.takeRepeatLocked(introline.Repeat) {
		t.Fatal("not exactly once")
	}
}

type repeatTalk struct {
	Talk
	from, to time.Time
}

func (r *repeatTalk) Repeated(_ string, from, to time.Time) { r.from, r.to = from, to }

func TestTheCueWindowStartsWhenItStartedEvenIfRecognisedEarly(t *testing.T) {
	talk := &repeatTalk{}
	c := &Call{s: &Service{Talk: talk}, meeting: &MeetingCall{Name: "x"}}
	before := time.Now()
	if _, ok := c.Repeat([][]byte{{1}, {2}}); !ok {
		t.Fatal("refused")
	}
	c.introFrame()
	if !c.takeRepeatLocked(introline.Repeat) {
		t.Fatal("not recognised")
	}
	c.introFrame()
	c.notes.flush()
	if talk.from.Before(before) || talk.from.After(talk.to) {
		t.Fatal(talk.from, talk.to)
	}
}
