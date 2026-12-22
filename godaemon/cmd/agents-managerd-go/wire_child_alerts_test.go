package main

import (
	"context"
	"errors"
	"net"
	"net/netip"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports/portstest"
)

const childAlertsSeed = `
INSERT INTO projects (id,path,label,created_at) VALUES ('p','/test/alerts','alerts','2026-01-01T00:00:00Z');
INSERT INTO bots (id,project_id,name,kind,hook_token,managed_by,parent_bot_id,deleted_at,created_at) VALUES
 ('parent','p','parent','claude','fixture','user',NULL,NULL,'2026-01-01T00:00:00Z'),
 ('kid','p','kid','claude','fixture','child','parent',NULL,'2026-01-01T00:00:00Z'),
 ('idle','p','idle','claude','fixture','child','parent',NULL,'2026-01-01T00:00:00Z'),
 ('user','p','user','claude','fixture','user','parent',NULL,'2026-01-01T00:00:00Z'),
 ('deleted','p','deleted','claude','fixture','child','parent','2026-01-01T00:00:01Z','2026-01-01T00:00:00Z'),
 ('no-parent','p','no-parent','claude','fixture','child',NULL,NULL,'2026-01-01T00:00:00Z'),
 ('blank-parent','p','blank-parent','claude','fixture','child',' ',NULL,'2026-01-01T00:00:00Z'),
 ('ended','p','ended','claude','fixture','child','parent',NULL,'2026-01-01T00:00:00Z');
INSERT INTO runs (id,bot_id,state,agent_status,pane_id,herdr_session,started_at) VALUES
 ('r-parent','parent','running','working','%1','default','2026-01-01T00:00:00Z'),
 ('r-kid','kid','running','blocked','%2','default','2026-01-01T00:00:00Z'),
 ('r-idle','idle','running','idle',CAST(X'FF' AS TEXT),'default','2026-01-01T00:00:00Z'),
 ('r-user','user','running','blocked',CAST(X'FF' AS TEXT),'default','2026-01-01T00:00:00Z'),
 ('r-deleted','deleted','running','blocked',CAST(X'FF' AS TEXT),'default','2026-01-01T00:00:00Z'),
 ('r-no-parent','no-parent','running','blocked',CAST(X'FF' AS TEXT),'default','2026-01-01T00:00:00Z'),
 ('r-blank-parent','blank-parent','running','blocked',CAST(X'FF' AS TEXT),'default','2026-01-01T00:00:00Z'),
 ('r-ended','ended','exited','blocked',CAST(X'FF' AS TEXT),'default','2026-01-01T00:00:00Z');
INSERT INTO conversations (id,bot_id,created_at) VALUES ('cp','parent','2026-01-01T00:00:00Z');
INSERT INTO turns (id,conversation_id,run_id,origin,status,delivery,created_at)
 VALUES ('tp','cp','r-parent','web','in_flight','ok','2026-01-01T00:00:01Z');`

type childAlertRetryClock struct {
	ports.Clock
	retries int
}

func (c *childAlertRetryClock) Sleep(context.Context, time.Duration) error {
	c.retries++
	return context.Canceled
}

func TestLiveChildAlertSweepQueuesTheEligibleChildDespiteUnrelatedBadRuns(t *testing.T) {
	opts := shadowOptions(t)
	opts.mode = ports.ModeLive
	opts.port = 28769
	c, err := newShadowCore(opts)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(c.closeShadowResources)
	t.Cleanup(c.state.Stop)
	t.Cleanup(releaseRouteRuntimes)
	c.rt = newRuntimeSet(c)
	out := &modeTestSideEffects{}
	c.outbound.http, c.outbound.ssh, c.outbound.push, c.outbound.stdio = out, out, out, out
	c.outbound.deployGit, c.outbound.deployActions = out, out
	c.outbound.listen = func(context.Context, netip.AddrPort, bool) (net.Listener, error) {
		out.count.Add(1)
		return nil, errors.New("test listener")
	}
	log := portstest.NewCallLog()
	herdr := portstest.NewFakeHerdrPort(log)
	herdr.SetScreen("%2", "Do you want to proceed?\n❯ 1. Yes\n  2. No")
	c.rt.HerdrPort = modeTestHerdr{herdr}
	c.rt.HostExec = modeTestHostExec{portstest.NewFakeHostExecPort(log)}
	c.rt.PaneProbe = modeTestPaneProbe{portstest.NewFakePaneProbe()}
	closeMaintenanceOnCleanup(t, c)
	if err := c.wireDomains(); err != nil {
		t.Fatal(err)
	}

	l12Exec(t, c, childAlertsSeed)
	clock := &childAlertRetryClock{Clock: c.rt.Clock}
	c.lcRun.run.Alerts.Clock = clock
	sweepChildAlertsAndWait(t, c)
	l12Want(t, "parent's queued alerts", l12Rows(t, c, "SELECT m.relay_from FROM turns t JOIN messages m ON m.turn_id=t.id WHERE t.conversation_id='cp' AND t.status='queued' AND m.role='user'"), "kid")
	if clock.retries != 0 || out.count.Load() != 0 || c.deny.Calls() != 0 {
		t.Fatalf("retries=%d, calls to other external ports=%d, denials=%d", clock.retries, out.count.Load(), c.deny.Calls())
	}
}

func TestShadowChildAlertSweepDoesNotCallOutside(t *testing.T) {
	c := shadowCore(t, func(opts *options) { opts.port = 28769 })
	l12Exec(t, c, childAlertsSeed)
	clock := &childAlertRetryClock{Clock: c.rt.Clock}
	c.lcRun.run.Alerts.Clock = clock
	sweepChildAlertsAndWait(t, c)
	if clock.retries != 1 || c.deny.Calls() != 0 {
		t.Fatalf("got %d replay read retries and %d external call attempts, want 1 and 0", clock.retries, c.deny.Calls())
	}
	l12Want(t, "parent's queued alerts", l12Rows(t, c, "SELECT m.relay_from FROM turns t JOIN messages m ON m.turn_id=t.id WHERE t.conversation_id='cp' AND t.status='queued' AND m.role='user'"))
}

func sweepChildAlertsAndWait(t *testing.T, c *core) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	c.lcRun.peers.SweepChildAlerts(ctx)
	if pending := c.state.Background.WaitFor(5 * time.Second); len(pending) != 0 {
		t.Fatalf("child alert workers still running: %v", pending)
	}
}
