package main

import (
	"testing"

	apischedules "github.com/Eden-Sun/agents-manager/godaemon/internal/api/schedules"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps"
)

func TestSchedulesLoopsStayUnregisteredWhileTheGroupIsOff(t *testing.T) {
	t.Cleanup(apischedules.Reset)
	t.Setenv(deps.P2GroupsEnv, "")
	fakeSchedulesSources(t)
	c := shadowCore(t, nil)
	if c.schedules.live == nil {
		t.Fatal("the assembly still builds the live host in shadow mode")
	}
	if hasLoop(c, "schedules-poller") {
		t.Fatal("the poller must not be registered while the schedules group is off")
	}
	if hasLoop(c, "agy-copy-sweep") {
		t.Fatal("the agy copy sweep must not be registered while the schedules group is off")
	}
}
