package runtime

import (
	"context"
	"errors"
	"sync"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/apibot/core"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/stop"
)

func (g *rig16) freshReceiptSession() string {
	session := db.NewULID()
	g.renameSession(session)
	return session
}

func (g *rig16) stoppingNative() *Native {
	g.t.Helper()
	g.api()
	native, err := NewNative(NativeDeps{Runtime: g.rt, Store: g.store, Locks: g.locks, Stopper: g.stop, Preflight: g.pre})
	if err != nil {
		g.t.Fatal(err)
	}
	g.t.Cleanup(native.Close)
	return native
}

func (g *rig16) liveSession(bot string) (string, int64) {
	g.t.Helper()
	var id string
	var generation int64
	if err := g.raw.QueryRow("SELECT id,generation FROM api_bot_sessions WHERE bot_id=? AND retired_at IS NULL", bot).Scan(&id, &generation); err != nil {
		g.t.Fatal(err)
	}
	return id, generation
}

func (g *rig16) watchCancel(k FullKey) <-chan struct{} {
	g.t.Helper()
	cancelled := make(chan struct{})
	g.rt.mu.Lock()
	defer g.rt.mu.Unlock()
	rec, ok := g.rt.controls[k]
	if !ok {
		g.t.Fatal("no control record for", k)
	}
	inner, once := rec.cancel, sync.Once{}
	rec.cancel = func() {
		once.Do(func() { close(cancelled) })
		inner()
	}
	return cancelled
}

func (g *rig16) setQuarantine(bot string, token *tag) {
	g.rt.mu.Lock()
	g.rt.quarantine[bot] = token
	g.rt.mu.Unlock()
}

func (g *rig16) quarantineToken(bot string) *tag {
	g.rt.mu.Lock()
	defer g.rt.mu.Unlock()
	return g.rt.quarantine[bot]
}

func TestRetireAfterStopPrunesStaleTerminalControlsOfEarlierRuns(t *testing.T) {
	t.Parallel()
	g := newRig16(t, nativeSeed)
	session := g.freshReceiptSession()
	other := g.addBot(db.NewULID(), db.NewULID(), db.NewULID(), db.NewULID(), "fixture")
	g.exec("UPDATE turns SET status='completed' WHERE id=?", other.TurnID)
	g.exec("UPDATE runs SET state='stopped',bot_id='r2-bot' WHERE id=?", other.RunID)
	stale := FullKey{BotID: "r2-bot", RunID: other.RunID, TurnID: other.TurnID}
	g.putControl(stale, JoinState{kind: joinJoined, completion: CompletionCompleted}, true)
	if err := g.retire(session); err != nil {
		t.Fatal(err)
	}
	if _, ok := g.control(stale); ok {
		t.Fatal("a terminal control of an earlier run is pruned")
	}
}

func TestFreshAppliedReceiptWaitsForActualOwnerExit(t *testing.T) {
	t.Parallel()
	g := newRig16(t, nativeSeed)
	native := g.stoppingNative()
	key := g.addBot("fresh-owner-bot", "fresh-owner-run", "fresh-owner-turn", "fresh-owner-conv", "fixture")
	entered, release := g.hold("api_same_run_owner_before_exit", key.RunID)
	defer release()
	if err := g.rt.Spawn(context.Background(), g.ports(answers("done")), key); err != nil {
		t.Fatal(err)
	}
	await16(t, entered, "api_same_run_owner_before_exit")
	session, generation := g.liveSession(key.BotID)
	if n := g.count("SELECT count(*) FROM api_bot_join_receipts WHERE session_id=? AND state='applied'", session); n != 1 {
		t.Fatal("applied receipts", n)
	}
	task := go16(func() error {
		return native.ExplicitRetire(context.Background(), key.BotID, FreshTarget{SessionID: session, Generation: generation})
	})
	waitFor(t, "run stopped", func() bool { return g.text("SELECT state FROM runs WHERE id=?", key.RunID) == "stopped" })
	pending16(t, task, "owner has not exited yet")
	if g.sessions(session) != 1 {
		t.Fatal("the session survives until the owner exits")
	}
	release()
	if err := result16(t, task, "retire"); err != nil {
		t.Fatal(err)
	}
	if g.sessions(session) != 0 {
		t.Fatal("the session is retired after the owner exits")
	}
}

func TestFreshWaitsForStopTrueJoinAndOwnerBeforeDeletion(t *testing.T) {
	t.Parallel()
	g := newRig16(t, nativeSeed)
	native := g.stoppingNative()
	key := g.addBot("fresh-join-bot", "fresh-join-run", "fresh-join-turn", "fresh-join-conv", "fixture")
	prov := answers("unused")
	entered, release := g.hold("api_run_runner_before_entry", key.RunID)
	defer release()
	if err := g.rt.Spawn(context.Background(), g.ports(prov), key); err != nil {
		t.Fatal(err)
	}
	await16(t, entered, "api_run_runner_before_entry")
	session, generation := g.liveSession(key.BotID)
	cancelled := g.watchCancel(key)
	task := go16(func() error {
		return native.ExplicitRetire(context.Background(), key.BotID, FreshTarget{SessionID: session, Generation: generation})
	})
	await16(t, cancelled, "stop cancels the runner")
	pending16(t, task, "retire waits for the true join")
	if g.sessions(session) != 1 {
		t.Fatal("nothing is deleted before the join")
	}
	release()
	if err := result16(t, task, "retire"); !errors.Is(err, RetireUnresolved) {
		t.Fatal("a true join without a durable receipt is not deletion proof:", err)
	}
	if got := g.evidence(session); got != [2]int64{1, 0} || prov.sends.Load() != 0 {
		t.Fatal(got, prov.sends.Load())
	}
}

func TestFreshDoesNotClearAReplacedOperationToken(t *testing.T) {
	t.Parallel()
	g := newRig16(t, nativeSeed)
	session := g.freshReceiptSession()
	entered, release := g.hold("api_fresh_before_commit", session)
	defer release()
	task := go16(func() error { return g.retire(session) })
	await16(t, entered, "api_fresh_before_commit")
	other := &tag{}
	g.setQuarantine("r2-bot", other)
	release()
	if err := result16(t, task, "retire"); !errors.Is(err, RetireUnconfirmed) {
		t.Fatal(err)
	}
	if g.quarantineToken("r2-bot") != other {
		t.Fatal("another operation's marker is left in place")
	}
	if g.sessions(session) != 0 {
		t.Fatal("the committed delete stands")
	}
}

func TestFreshQuarantinePreflightRejectsBeforeStopOrMutation(t *testing.T) {
	t.Parallel()
	g := newRig16(t, nativeSeed)
	g.exec("UPDATE runs SET state='running' WHERE id='r2-run'")
	g.exec("INSERT INTO turns(id,conversation_id,run_id,origin,status,delivery,created_at) VALUES('fresh-inflight','r2-conv','r2-run','web','in_flight','ok',?)", db.Now())
	g.exec("INSERT INTO api_bot_attempts(id,session_id,bot_id,generation,ordinal,request_hash,requested_speed,state,reserved_microusd,pricing_version,created_at) VALUES('fresh-preflight-hold','r2-session','r2-bot',1,0,'fixture','standard','reserved',123,'fixture',?)", db.Now())
	g.setQuarantine("r2-bot", &tag{})
	if err := g.retire("r2-session"); !errors.Is(err, RetireUnconfirmed) {
		t.Fatal(err)
	}
	got := g.text("SELECT r.state||'|'||t.status||'|'||a.state||'|'||a.reserved_microusd||'|'||(SELECT count(*) FROM api_bot_sessions WHERE id='r2-session')||'|'||(SELECT count(*) FROM api_bot_join_receipts WHERE session_id='r2-session') FROM runs r JOIN turns t ON t.run_id=r.id JOIN api_bot_attempts a ON a.id='fresh-preflight-hold' WHERE r.id='r2-run' AND t.id='fresh-inflight'")
	if got != "running|in_flight|reserved|123|1|1" {
		t.Fatal(got)
	}
	if g.stopper.calls.Load() != 0 {
		t.Fatal("the quarantine preflight rejects before stopping the bot")
	}
}

func TestFreshMemoryCASMismatchQuarantinesOnlyAffectedBot(t *testing.T) {
	t.Parallel()
	g := newRig16(t, nativeSeed)
	session := g.freshReceiptSession()
	prov := answers("other bot answer")
	p := g.ports(prov)
	entered, release := g.hold("api_fresh_after_commit", session)
	defer release()
	task := go16(func() error { return g.retire(session) })
	await16(t, entered, "api_fresh_after_commit")
	successor := SessionCursor{Identity: core.AdapterIdentity{SessionID: "successor", BotID: "r2-bot", RunID: "successor-run", TurnID: "successor-turn", Generation: 2}, Revision: 1}
	g.rt.PutSessionCursor(successor)
	release()
	if err := result16(t, task, "retire"); !errors.Is(err, RetireUnconfirmed) {
		t.Fatal(err)
	}
	if cur, ok := g.rt.SessionCursorOf("r2-bot"); !ok || cur != successor {
		t.Fatal("the successor cursor is left alone")
	}
	if err := g.rt.Spawn(context.Background(), p, FullKey{BotID: "r2-bot", RunID: "successor-run", TurnID: "successor-turn"}); !errors.Is(err, stop.APIUnconfirmed) {
		t.Fatal(err)
	}
	other := g.addBot(db.NewULID(), db.NewULID(), db.NewULID(), db.NewULID(), "fixture")
	if err := g.rt.Spawn(context.Background(), p, other); err != nil {
		t.Fatal(err)
	}
	g.waitTurn(other.TurnID, "completed")
	if prov.sends.Load() != 1 {
		t.Fatal("only the unaffected bot dispatches", prov.sends.Load())
	}
}
