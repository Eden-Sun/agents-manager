package main

import (
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

func TestWiredFoldStuckReachesTheSupervisorIncidentStateByHostAndBot(t *testing.T) {
	c, _, _ := liveStartupUpdateCore(t)
	n := int64(8)
	c.lcPoll.spool.NoteFoldStuck("local", "b1", &n)
	n = 16
	c.lcPoll.spool.NoteFoldStuck("local", "b1", &n)
	if got := c.sup.w.Incidents.SpoolFoldStuckSnapshot()["local/b1"]; got != (ports.SpoolFoldStuck{Rounds: 2, Bytes: 16}) {
		t.Fatalf("incident state = %+v, want rounds 2 bytes 16 under local/b1", got)
	}
	c.lcPoll.spool.NoteFoldStuck("local", "b1", nil)
	if snap := c.sup.w.Incidents.SpoolFoldStuckSnapshot(); len(snap) != 0 {
		t.Fatalf("cleared fold is still in the incident state: %+v", snap)
	}
}
