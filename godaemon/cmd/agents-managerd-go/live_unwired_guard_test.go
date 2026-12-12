//go:build linux

package main

import (
	"testing"
)

func TestLiveSupervisorLateBoundPortsAreAssigned(t *testing.T) {
	opts := liveFixture(t)
	c, err := buildCoreForTest(t, opts)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.shutdown(nil) })
	d := c.sup.w.ResponderDeps()
	for name, ok := range map[string]bool{
		"responder quota store":         d.Quota != nil,
		"responder prompt orchestrator": d.Prompter != nil,
		"responder login probe":         d.Login != nil,
		"responder notify config":       d.Config != nil,
		"segments idle spawner":         c.sup.w.Segments.Spawn != nil,
		"segments responder":            c.sup.w.Segments.Responder != nil,
	} {
		if !ok {
			t.Errorf("late-bound supervisor port unset in live core: %s", name)
		}
	}
}
