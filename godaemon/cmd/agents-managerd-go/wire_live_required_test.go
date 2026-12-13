package main

import (
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports/portstest"
)

func TestLiveStartupRefusesAGroupItCannotWireInsteadOfLeavingItToRust(t *testing.T) {
	c, err := buildCoreForTest(t, liveFixture(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.shutdown(nil) })
	if c.rt.Mode != ports.ModeLive {
		t.Fatalf("mode = %s", c.rt.Mode)
	}
	refuses := func(group string, wire func(*core) error) {
		t.Helper()
		err := wire(c)
		if err == nil || !strings.Contains(err.Error(), group) {
			t.Fatalf("%s: got %v, want a startup error naming the group", group, err)
		}
	}

	exec := c.rt.HostExec
	c.rt.HostExec = portstest.NewFakeHostExecPort(portstest.NewCallLog())
	refuses("github", wireProjectGitHub)
	refuses("ledger deploy_state", wireLedgerDeploy)
	refuses("projgit", wireProjectGit)
	c.rt.HostExec = nil
	refuses("github", wireProjectGitHub)
	c.rt.HostExec = exec

	restore := w7Without(&c.lcObs.peers.quotas)()
	refuses("peers", wireProjectPeers)
	restore()

	prev := schedulesFrom
	t.Cleanup(func() { schedulesFrom = prev })
	schedulesFrom = func(c *core) schedulesSources {
		src := prev(c)
		src.Starter = nil
		return src
	}
	refuses("schedules", wireSchedules)
	schedulesFrom = prev
}

func TestNonLiveStartupStillLeavesAnUnwiredGroupOut(t *testing.T) {
	c := &core{rt: ports.RuntimeSet{Mode: ports.ModeReplay}}
	for name, wire := range map[string]func(*core) error{
		"github": wireProjectGitHub, "ledger": wireLedgerDeploy,
	} {
		if err := wire(c); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
	}
}
