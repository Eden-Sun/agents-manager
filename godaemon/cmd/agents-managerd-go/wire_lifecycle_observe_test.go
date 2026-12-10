package main

import (
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

func TestObserveWiringOwnsTheCaptureParserAndItsTrackers(t *testing.T) {
	c := shadowCore(t, nil)
	if err := c.validate(); err != nil {
		t.Fatal(err)
	}
	if c.rt.CaptureParser == nil || c.rt.CaptureParser.PortMode() != ports.ModeReplay {
		t.Fatalf("the capture parser must be wired in the runtime set's mode, got %v", c.rt.CaptureParser)
	}
	if _, pending := pendingPorts["CaptureParser"]; pending {
		t.Fatal("CaptureParser is wired but still listed in pendingPorts")
	}
	if !c.rt.CaptureParser.StillBusy("✻ Thinking… (3s · esc to interrupt)\n") {
		t.Fatal("the wired parser does not apply the claude rules")
	}
	w := c.lcObs
	if w.unported == nil || w.compacting == nil || w.paused == nil || w.agyCompactions == nil || w.screen == nil {
		t.Fatalf("observe wiring has a hole: %+v", w)
	}
	if !w.screen.ComposerVisible("hello\n────────\n❯ \n────────\n  ⏵⏵ accept edits on") {
		t.Fatal("the observed screen does not reach the claude composer rules")
	}
}

func TestObserveWiringBuildsOneTrackerSetPerCore(t *testing.T) {
	a, b := shadowCore(t, nil), shadowCore(t, nil)
	if a.lcObs.compacting == b.lcObs.compacting || a.lcObs.paused == b.lcObs.paused || a.lcObs.unported == b.lcObs.unported {
		t.Fatal("two cores share observe trackers")
	}
	if a.deny.Calls() != 0 {
		t.Fatalf("wiring reached the outside world %d times", a.deny.Calls())
	}
}
