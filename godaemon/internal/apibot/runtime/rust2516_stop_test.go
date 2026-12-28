package runtime

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/apibot/core"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/stop"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

type heldProvider struct {
	*spawnProvider
}

func (p heldProvider) Send(ctx context.Context, _ core.Transport, _ core.QuotedRequest, _ func(core.StreamProgress)) (core.Response, error) {
	p.sends.Add(1)
	select {
	case <-p.gate:
		return answer("late"), nil
	case <-ctx.Done():
		return core.Response{}, &core.APIError{Code: core.CodeCancelled}
	}
}

func held() *spawnProvider { return &spawnProvider{gate: make(chan struct{})} }

func (g *rig16) heldPorts(p *spawnProvider) *dbPorts {
	ports := g.ports(p)
	ports.override = heldProvider{p}
	return ports
}

func (g *rig16) stoppingCAS() {
	g.t.Helper()
	res, err := g.raw.Exec("UPDATE runs SET state='stopping' WHERE id='r' AND bot_id='b' AND state='running'")
	if err != nil {
		g.t.Fatal(err)
	}
	if n, _ := res.RowsAffected(); n != 1 {
		g.t.Fatal("stop claims the running row with a CAS")
	}
}

func (g *rig16) attempt() string {
	return g.text("SELECT state||'|'||COALESCE(estimated_microusd,'-')||'|'||reserved_microusd FROM api_bot_attempts WHERE bot_id='b' AND run_id='r'")
}

func (g *rig16) waitSends(p *spawnProvider, n int32) {
	g.t.Helper()
	waitFor(g.t, "provider request", func() bool { return p.sends.Load() >= n })
}

func TestStoppingDuringHeldHTTPWaitsForJoinAndKeepsTheReservation(t *testing.T) {
	t.Parallel()
	g := newRig16(t, seed16)
	prov := held()
	if err := g.rt.Spawn(context.Background(), g.heldPorts(prov), key16); err != nil {
		t.Fatal(err)
	}
	g.waitSends(prov, 1)
	g.stoppingCAS()
	completion, err := g.rt.CancelAndJoin(context.Background(), key16)
	if err != nil || completion != CompletionCancelled {
		t.Fatal(completion, err)
	}
	if g.rt.Live(context.Background(), key16) {
		t.Fatal("the return follows the real task join")
	}
	close(prov.gate)
	if got := g.attempt(); got != "reserved|-|1000" {
		t.Fatal("a cancelled request keeps its reservation", got)
	}
}

func TestIdleStopProofDrainsPreCASAdmissionBeforeJoiningLiveRunner(t *testing.T) {
	t.Parallel()
	g := newRig16(t, seed16)
	prov := held()
	p := g.heldPorts(prov)
	ownerWrites, releaseOwnerWrites := g.hold("api_run_spawn_after_owner_writes", "r")
	registry, releaseRegistry := g.hold("api_run_spawn_after_registry", "r")
	spawn := go16(func() error { return g.rt.Spawn(context.Background(), p, key16) })
	await16(t, ownerWrites, "owner writes")
	releaseOwnerWrites()
	await16(t, registry, "registry install")
	g.waitSends(prov, 1)
	g.stoppingCAS()
	proof := go16(func() error {
		got, err := g.rt.StopProof(context.Background(), RunKey{BotID: "b", RunID: "r"})
		if err == nil && (got.Evidence.NoLiveRunner || got.Evidence.TurnID != "t" || got.Evidence.Completion != CompletionCancelled) {
			return fmt.Errorf("evidence %+v", got.Evidence)
		}
		return err
	})
	pending16(t, proof, "proof behind the spawn-held admission gate")
	if prov.sends.Load() != 1 {
		t.Fatal("exactly one request while held")
	}
	g.exec("UPDATE turns SET status='completed',completed_at=? WHERE id='t'", db.Now())
	releaseRegistry()
	if err := result16(t, spawn, "spawn"); err != nil {
		t.Fatal(err)
	}
	if err := result16(t, proof, "stop proof"); err != nil {
		t.Fatal("the admitted runner is cancelled and truly joined before the proof returns", err)
	}
	if err := g.rt.Spawn(context.Background(), p, key16); !errors.Is(err, stop.APIBusy) {
		t.Fatal(err)
	}
	waitFor(t, "runner join", func() bool { return !g.rt.Live(context.Background(), key16) })
	if got := g.attempt(); got != "reserved|-|1000" {
		t.Fatal(got)
	}
}

func TestIdleStopProofDrainsSpawnPausedAfterOwnerWritesBeforeRegistry(t *testing.T) {
	t.Parallel()
	g := newRig16(t, seed16)
	p := g.heldPorts(held())
	ownerWrites, releaseOwnerWrites := g.hold("api_run_spawn_after_owner_writes", "r")
	registry, releaseRegistry := g.hold("api_run_spawn_after_registry", "r")
	runner, releaseRunner := g.hold("api_run_runner_before_entry", "r")
	spawn := go16(func() error { return g.rt.Spawn(context.Background(), p, key16) })
	await16(t, ownerWrites, "owner writes")
	if _, has := g.control(key16); g.rt.RegistryActive("r") || has {
		t.Fatal("the stop CAS happens before the slot and the control exist")
	}
	g.stoppingCAS()
	atAdmission := make(chan struct{})
	g.arm("api_run_stop_before_admission", "r", func() { close(atAdmission) })
	proof := go16(func() error {
		got, err := g.rt.StopProof(context.Background(), RunKey{BotID: "b", RunID: "r"})
		if err == nil && (got.Evidence.NoLiveRunner || got.Evidence.TurnID != "t" || got.Evidence.Completion != CompletionCancelled) {
			return fmt.Errorf("evidence %+v", got.Evidence)
		}
		return err
	})
	await16(t, atAdmission, "proof at the admission gate")
	pending16(t, proof, "proof behind the shared gate")
	releaseOwnerWrites()
	await16(t, registry, "registry install")
	await16(t, runner, "runner pre-entry gate")
	if !g.rt.RegistryActive("r") {
		t.Fatal("the run stays live in the registry while the runner is held")
	}
	g.exec("UPDATE turns SET status='completed',completed_at=? WHERE id='t'", db.Now())
	releaseRegistry()
	if err := result16(t, spawn, "spawn"); err != nil {
		t.Fatal(err)
	}
	pending16(t, proof, "proof before the runner joins")
	if !g.rt.Live(context.Background(), key16) {
		t.Fatal("the tracked runner stays live until its gate is released")
	}
	g.waitCancelSignal("r")
	releaseRunner()
	if err := result16(t, proof, "stop proof"); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "runner join", func() bool { return !g.rt.Live(context.Background(), key16) })
}

func TestNativeJoinErrorIsBusyForStartAndStopDoesNotForgeJoin(t *testing.T) {
	t.Parallel()
	g := newRig16(t, seed16)
	g.putControl(key16, JoinState{kind: joinJoined, err: JoinUnconfirmed}, true)
	g.rt.cleanupTerminalControls(context.Background())
	if _, err := g.rt.NativeStartGuard(context.Background(), RunKey{BotID: "b", RunID: "another-run"}); !errors.Is(err, stop.APIBusy) {
		t.Fatal(err)
	}
	if _, err := g.stopBot("b"); err == nil {
		t.Fatal("an unconfirmed join must not be reported as a successful stop")
	}
	if _, has := g.control(key16); !has || g.runState() != "stopping" {
		t.Fatal("the control stays and the run stays stopping")
	}
}

func TestNativeShutdownAfterDeliveryCommitNeverReleasesRunner(t *testing.T) {
	t.Parallel()
	g := newRig16(t, seed16)
	g.exec("UPDATE turns SET delivery='pending' WHERE id='t'")
	prov := answers("unused")
	p := g.ports(prov)
	var tools atomic.Int32
	p.tools = countingTools{&tools}
	reached, release := g.hold("api_native_after_delivery_commit", "t")
	spawn := go16(func() error { return g.rt.SpawnNative(context.Background(), p, key16) })
	await16(t, reached, "api_native_after_delivery_commit")
	g.shutdown()
	release()
	if err := result16(t, spawn, "native spawn"); err == nil {
		t.Fatal("a shutdown after the delivery commit must not admit the turn")
	}
	if g.rt.RegistryActive("r") || g.rt.ControlCount() != 0 {
		t.Fatal("the unstarted runner is joined and its control removed")
	}
	if prov.sends.Load() != 0 || tools.Load() != 0 || g.text("SELECT status FROM turns WHERE id='t'") == "completed" {
		t.Fatal("the runner is never released")
	}
}

func TestFakePortPersistsFirstTurnRebindsAndPrunesTerminalControlRecords(t *testing.T) {
	t.Parallel()
	g := newRig16(t, seedNoAPI16)
	prov := &spawnProvider{}
	for n := 0; n < 8; n++ {
		prov.replies = append(prov.replies, answer(fmt.Sprintf("answer %d", n)))
	}
	p := g.ports(prov)
	for n := 0; n < 8; n++ {
		run, turn := fmt.Sprintf("run-%d", n), fmt.Sprintf("turn-%d", n)
		key := g.addBot("api", run, turn, "conv", fmt.Sprintf("turn %d", n))
		if n == 0 {
			for _, wrong := range []FullKey{{BotID: "missing", RunID: run, TurnID: turn}, {BotID: "api", RunID: run, TurnID: "missing"}, {BotID: "api", RunID: "missing", TurnID: turn}} {
				if err := g.rt.Spawn(context.Background(), p, wrong); !errors.Is(err, stop.APIIdentityMismatch) {
					t.Fatal(wrong, err)
				}
			}
			if prov.sends.Load() != 0 {
				t.Fatal("bad ownership is rejected before any request")
			}
			a := go16(func() error { return g.rt.Spawn(context.Background(), p, key) })
			b := go16(func() error { return g.rt.Spawn(context.Background(), p, key) })
			ra, rb := result16(t, a, "spawn a"), result16(t, b, "spawn b")
			if !(ra == nil && errors.Is(rb, stop.APIBusy)) && !(rb == nil && errors.Is(ra, stop.APIBusy)) {
				t.Fatal("simultaneous same-run admission has one owner and one busy result", ra, rb)
			}
		} else if err := g.rt.Spawn(context.Background(), p, key); err != nil {
			t.Fatal(n, err)
		}
		g.waitSends(prov, int32(n+1))
		if g.count("SELECT count(*) FROM api_bot_sessions WHERE bot_id='api' AND retired_at IS NULL") != 1 {
			t.Fatal("parallel spawn cannot create a second session")
		}
		g.waitOwnerExit(key)
		g.waitTurn(turn, "completed")
		if g.count("SELECT count(*) FROM api_bot_sessions s, json_each(s.checkpoint_json,'$.messages') m WHERE s.bot_id='api' AND s.retired_at IS NULL AND json_extract(m.value,'$.content')=?", fmt.Sprintf("turn %d", n)) != 1 {
			t.Fatal("every turn's prompt is durable before it is run")
		}
		if stopped, err := g.stopBot("api"); err != nil || !stopped {
			t.Fatal(stopped, err)
		}
		if got := g.text("SELECT r.state||'|'||t.status FROM runs r JOIN turns t ON t.run_id=r.id WHERE r.id=? AND t.id=?", run, turn); got != "stopped|completed" {
			t.Fatal(got)
		}
		g.rt.Live(context.Background(), key)
		if c := g.rt.ControlCount(); c > 1 {
			t.Fatal("terminal control records pruned", c)
		}
	}
	if prov.sends.Load() != 8 {
		t.Fatal("the first turn and each rebind submit exactly one request", prov.sends.Load())
	}
}

func TestIdleLifecycleStopCommitsAfterEmptyRegistryProofAndBlocksLaterSpawn(t *testing.T) {
	t.Parallel()
	g := newRig16(t, seed16)
	prov := answers("unused")
	g.exec("UPDATE turns SET status='completed',completed_at=? WHERE id='t'", db.Now())
	if stopped, err := g.stopBot("b"); err != nil || !stopped {
		t.Fatal(stopped, err)
	}
	if g.runState() != "stopped" || g.text("SELECT status FROM turns WHERE id='t'") != "completed" {
		t.Fatal("an idle proof does not rewrite a terminal turn")
	}
	if err := g.rt.Spawn(context.Background(), g.ports(prov), key16); !errors.Is(err, stop.APIIdentityMismatch) || prov.sends.Load() != 0 {
		t.Fatal(err)
	}
}

func TestLifecycleStopRecoversHeldHTTPAttemptAsUnknownWithoutReleasingItsReservation(t *testing.T) {
	t.Parallel()
	g := newRig16(t, seed16)
	prov := held()
	if err := g.rt.Spawn(context.Background(), g.heldPorts(prov), key16); err != nil {
		t.Fatal(err)
	}
	g.waitSends(prov, 1)
	if stopped, err := g.stopBot("b"); err != nil || !stopped {
		t.Fatal(stopped, err)
	}
	if got := g.attempt(); got != "unknown|-|1000" {
		t.Fatal(got)
	}
	close(prov.gate)
	if got := g.attempt(); got != "unknown|-|1000" || g.runState() != "stopped" {
		t.Fatal("a late response changes nothing", got)
	}
}

func TestMissingOwnerAndCompletedTurnDoNotForgeAJoinReceipt(t *testing.T) {
	t.Parallel()
	g := newRig16(t, seed16)
	_, err := g.stopBot("b")
	var lc *ports.LcError
	if !errors.As(err, &lc) || lc.Kind != ports.LcUpstream || !strings.HasPrefix(lc.Message, "api_bot_stop_unconfirmed:unconfirmed") {
		t.Fatal("a missing runner owner cannot make the lifecycle stop succeed", err)
	}
	if g.runState() != "stopping" || g.text("SELECT status FROM turns WHERE id='t'") != "in_flight" {
		t.Fatal("the run stays stopping and the turn stays in flight")
	}
	if _, err := g.rt.CancelAndJoin(context.Background(), key16); !errors.Is(err, stop.APIUnconfirmed) {
		t.Fatal(err)
	}
	g.exec("UPDATE turns SET status='completed',completed_at=? WHERE id='t'", db.Now())
	if _, err := g.rt.CancelAndJoin(context.Background(), key16); !errors.Is(err, stop.APIUnconfirmed) {
		t.Fatal("a completed turn row cannot replace the missing join owner", err)
	}
	prov := answers("answer")
	key := g.addBot("b2", "r2", "t2", "c2", "terminal DB row is not an in-flight owner")
	if err := g.rt.Spawn(context.Background(), g.ports(prov), key); err != nil {
		t.Fatal(err)
	}
	g.waitSends(prov, 1)
	g.waitOwnerExit(key)
	g.waitTurn("t2", "completed")
	g.exec("UPDATE runs SET state='stopping' WHERE id='r2'")
	if _, err := g.rt.CancelAndJoin(context.Background(), key); !errors.Is(err, stop.APIIdentityMismatch) {
		t.Fatal("a completed row cannot impersonate the lifecycle join receipt", err)
	}
}

func TestDroppingPendingPortWaiterPreservesTheSameJoinReceipt(t *testing.T) {
	t.Parallel()
	g := newRig16(t, seed16)
	entered, release := g.hold("api_run_runner_before_entry", "r")
	if err := g.rt.Spawn(context.Background(), g.heldPorts(held()), key16); err != nil {
		t.Fatal(err)
	}
	await16(t, entered, "runner entry")
	g.exec("UPDATE runs SET state='stopping' WHERE id='r' AND bot_id='b'")
	cancelled := g.watchCancel(key16)
	ctx, drop := context.WithCancel(context.Background())
	waiter := go16(func() error {
		_, err := g.rt.CancelAndJoin(ctx, key16)
		return err
	})
	await16(t, cancelled, "the first waiter requests cancellation")
	pending16(t, waiter, "waiter before the runner joins")
	drop()
	if err := result16(t, waiter, "dropped waiter"); err == nil {
		t.Fatal("a dropped waiter confirms nothing")
	}
	if !g.rt.Live(context.Background(), key16) {
		t.Fatal("dropping the waiter leaves the runner and its receipt alone")
	}
	release()
	completion, err := g.rt.CancelAndJoin(context.Background(), key16)
	if err != nil || completion != CompletionCancelled {
		t.Fatal(completion, err)
	}
	if g.rt.Live(context.Background(), key16) {
		t.Fatal("the same receipt reports the join")
	}
}
