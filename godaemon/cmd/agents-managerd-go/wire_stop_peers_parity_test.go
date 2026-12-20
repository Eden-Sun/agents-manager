package main

import (
	"context"
	"reflect"
	"runtime"
	"slices"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/agytty"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/queue"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/sendwire"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/stop"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/stuckturns"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports/portstest"
)

func TestStopPreviewTransitionsTheCorePreviewRow(t *testing.T) {
	c := shadowCore(t, nil)
	c.rt.Mode = ports.ModeLive
	err := wirePreview(c)
	c.rt.Mode = ports.ModeReplay
	if err != nil {
		t.Fatal(err)
	}
	tunnels := &countingTunnels{}
	c.preview.sources.tunnels = tunnels
	seedTurnBot(t, c, "")
	wireExec(t, c, `INSERT INTO bot_previews (bot_id,host,port,dir,status,started_at,updated_at,source)
 VALUES ('b','m4p',5173,'/test','running','2026-01-01','2026-01-01','attached')`)
	before := c.deny.Calls()
	if !c.lcRun.peers.StopPreview(t.Context(), "b", nil) {
		t.Fatal("wired stop hook refused")
	}
	if rows := l3Rows(t, c, "SELECT status FROM bot_previews WHERE bot_id='b'"); !slices.Equal(rows, []string{"off"}) || c.deny.Calls() != before {
		t.Fatalf("preview state = %v, denied calls = %d", rows, c.deny.Calls()-before)
	}
	if tunnels.opens.Load() != 0 || tunnels.closes.Load() != 0 {
		t.Fatal("stopping the fixture reached the tunnel source")
	}
	backlog, _ := c.bus.Backlog(0)
	for _, ev := range backlog {
		if ev.Kind == "preview_changed" {
			return
		}
	}
	t.Fatalf("missing core preview event: %+v", backlog)
}

type stopEchoPort struct {
	ports.HerdrPort
	calls []portstest.RecordedHerdrCall
}

func (h *stopEchoPort) PaneProcessInfo(_ context.Context, fence ports.HostFence, session ports.SessionID, pane string) ([]ports.HerdrProcessInfo, error) {
	h.calls = append(h.calls, portstest.RecordedHerdrCall{Method: "pane.process_info", Fence: fence, Session: session, PaneID: pane})
	pid := int64(4242)
	return []ports.HerdrProcessInfo{{PID: &pid, Argv: []string{"/fake/agy"}}}, nil
}

func TestRestoreAgyEchoUsesTheCorePortsAndOriginalFence(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("transcript reading (OpenRegular) is unsupported_on_windows and not yet ported")
	}
	c := shadowCore(t, nil)
	log := portstest.NewCallLog()
	commands := portstest.NewFakeHostExecPort(log)
	proc := &stopEchoPort{HerdrPort: c.rt.HerdrPort}
	c.rt.HerdrPort, c.rt.HostExec = proc, commands
	fence := ports.HostFence{HostID: "test-host", Generation: 7}
	discover, restore := agytty.DiscoverScript(4242), agytty.RestoreScript(4242, "pts/3")
	commands.SetExecResult(discover, ports.ExecResult{Stdout: "pts/3 /fake/agy"})
	commands.SetExecResult(restore, ports.ExecResult{Stdout: "restored"})
	c.lcRun.peers.RestoreAgyEcho(t.Context(), fence, "test-session", "test-pane")
	wantProc := []portstest.RecordedHerdrCall{{Method: "pane.process_info", Fence: fence, Session: "test-session", PaneID: "test-pane"}}
	wantExec := []portstest.CallEntry{
		{Seq: 1, Port: "host_exec", Method: "exec", Detail: map[string]any{"host": fence.HostID, "cmd": discover}},
		{Seq: 2, Port: "host_exec", Method: "exec", Detail: map[string]any{"host": fence.HostID, "cmd": restore}},
	}
	if !reflect.DeepEqual(proc.calls, wantProc) || !reflect.DeepEqual(log.Snapshot(), wantExec) {
		t.Fatalf("process calls=%+v, exec calls=%+v", proc.calls, log.Snapshot())
	}
}

type heldStopRetries struct{ names []string }

func (*heldStopRetries) PortMode() ports.Mode { return ports.ModeReplay }
func (*heldStopRetries) Wait()                {}
func (h *heldStopRetries) Go(_ context.Context, name string, _ func(context.Context)) {
	h.names = append(h.names, name)
}

func TestRecordDeliveryDefersAnUncommittedWriteOnTheSameOwedService(t *testing.T) {
	c := shadowCore(t, nil)
	seedTurnBot(t, c, `INSERT INTO turns (id,conversation_id,run_id,origin,status,delivery,created_at)
 VALUES ('t','c','r','web','in_flight','pending','2026-01-01');`)
	shared := c.lcTurn.shared()
	rt := c.rt
	rt.Clock = portstest.NewFakeClock(0)
	jobs := &heldStopRetries{}
	rt.BgTasks = jobs
	wiring, err := sendwire.Build(sendwire.Env{RT: &rt, Store: c.store, BootID: c.state.BootID(), Events: c.bus, Holds: c.holds, Late: shared.Late, KeepWarm: shared.KeepWarm, Ext: func() sendwire.Ext { return c.lcSend.peers }})
	if err != nil {
		t.Fatal(err)
	}
	c.lcSend.send = wiring
	delivery := func() []string {
		return l3Rows(t, c, "SELECT delivery || '|' || COALESCE(delivered_at, '') FROM turns WHERE id='t'")
	}
	l3DDL(t, c, `CREATE TRIGGER hold_stop_delivery BEFORE UPDATE OF delivery ON turns BEGIN SELECT RAISE(ABORT,'write unavailable'); END;`)
	const at = "2026-02-01T00:00:00.000Z"
	c.lcRun.peers.RecordDelivery(t.Context(), "b", "t", stop.DeliveryRecord{Stored: "ok", Verified: true}, at)
	if got := delivery(); !slices.Equal(got, []string{"pending|"}) || !slices.Equal(jobs.names, []string{"owed-delivery-retry"}) {
		t.Fatalf("delivery=%v, scheduled=%v", got, jobs.names)
	}
	l3DDL(t, c, "DROP TRIGGER hold_stop_delivery")
	guard, err := rt.BotLock.LockBot(t.Context(), "b")
	if err != nil {
		t.Fatal(err)
	}
	defer guard.Unlock()
	if err := wiring.Owed.SettleLocked(t.Context(), "b"); err != nil {
		t.Fatal(err)
	}
	got := l3Rows(t, c, "SELECT delivery || '|' || delivered_at FROM turns WHERE id='t'")
	if !slices.Equal(got, []string{"ok|" + at}) {
		t.Fatalf("same owed service did not commit the original delivery: %v", got)
	}
}

func TestRunExitThroughStopAndReconcileSharesTheCoreQueue(t *testing.T) {
	c := shadowCore(t, nil)
	seedTurnBot(t, c, "")
	ctx := t.Context()
	if got := c.lcRun.peers.MarkRunExited(ctx, "r", "stop test"); got != queue.ExitRecorded {
		t.Fatalf("exit = %v", got)
	}
	world := reconcileWorld{c: c}
	if got := world.MarkRunExited(ctx, "r", "reconcile test"); got != queue.ExitAlreadyEnded {
		t.Fatalf("second exit = %v", got)
	}
	if rows := l3Rows(t, c, "SELECT state || '|' || exit_reason FROM runs WHERE id='r'"); !slices.Equal(rows, []string{"exited|stop test"}) {
		t.Fatalf("run state = %v", rows)
	}
}

func TestReconcileSweepsTheCoreStuckTurnTimersForTheRequestedHost(t *testing.T) {
	c := shadowCore(t, nil)
	seedTurnBot(t, c, `INSERT INTO turns (id,conversation_id,run_id,origin,status,delivery,created_at)
 VALUES ('t','c','r','web','in_flight','ok','2026-01-01');`)
	clock := portstest.NewFakeClock(0)
	svc := stuckturns.New(stuckturns.Deps{Store: c.store, Clock: clock})
	c.lcPoll.stuck = svc
	world := reconcileWorld{c: c}
	world.SweepStuckTurns(t.Context(), "other-host")
	if svc.Timers().Len() != 0 {
		t.Fatal("sweep for another host changed the core timers")
	}
	world.SweepStuckTurns(t.Context(), "m4p")
	if got, ok := svc.Timers().IdleFor("r", clock.MonoNow()); !ok || got != 0 {
		t.Fatalf("idle timer = %v, present=%v", got, ok)
	}
}
