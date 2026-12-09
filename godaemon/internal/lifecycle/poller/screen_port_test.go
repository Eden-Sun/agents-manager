package poller

import (
	"strings"
	"testing"
)

func TestTheStallMessageSaysAnEnterWasReSent(t *testing.T) {
	if !strings.Contains(StallReason(nil, true, 12), "補送") {
		t.Fatal("nudged stall does not say the enter was re-sent")
	}
	if strings.Contains(StallReason(nil, false, 12), "補送") {
		t.Fatal("un-nudged stall claims an enter was re-sent")
	}
}

func TestTheStallMessageNamesTheDeadlineItWasJudgedBy(t *testing.T) {
	if !strings.Contains(StallReason(nil, false, 12), "12 秒") {
		t.Fatal("local deadline not named")
	}
	if !strings.Contains(StallReason(nil, false, 42), "42 秒") {
		t.Fatal("remote deadline not named")
	}
	if strings.Contains(StallReason(nil, false, 42), "12 秒") {
		t.Fatal("message hard-codes 12 seconds")
	}
}

func TestAPaneThatNeverRenderedAnythingGetsALongerGrace(t *testing.T) {
	if IdleThreshold(true, "idle") != IdlePolls {
		t.Fatal("rendered idle pane")
	}
	if IdleThreshold(false, "idle") != IdlePollsSilent {
		t.Fatal("silent idle pane")
	}
	if IdleThreshold(true, "working") != IdlePollsSilent {
		t.Fatal("working pane")
	}
	if IdleThreshold(false, "working") != IdlePollsSilent {
		t.Fatal("silent working pane")
	}
	if IdleThreshold(true, "") != IdlePolls {
		t.Fatal("empty status")
	}
	if IdlePollsSilent <= IdlePolls*3 {
		t.Fatal("silent grace is not clearly longer")
	}
}
