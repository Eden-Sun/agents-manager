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
