package runtime

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/apibot/core"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/stop"
)

var r2Key = FullKey{BotID: "r2-bot", RunID: "r2-run", TurnID: "r2-turn"}

func (g *rig16) retire(session string) error {
	return g.native.ExplicitRetire(context.Background(), "r2-bot", FreshTarget{SessionID: session, Generation: 1})
}

func (g *rig16) evidence(session string) [2]int64 {
	return [2]int64{g.sessions(session), g.count("SELECT count(*) FROM api_bot_join_receipts WHERE session_id=?", session)}
}

func (g *rig16) commitFault(name string) {
	g.ddl("CREATE TABLE " + name + "_parent(id INTEGER PRIMARY KEY)")
	g.ddl("CREATE TABLE " + name + "_child(parent INTEGER REFERENCES " + name + "_parent(id) DEFERRABLE INITIALLY DEFERRED)")
	g.ddl("CREATE TRIGGER " + name + "_fault AFTER DELETE ON api_bot_sessions BEGIN INSERT INTO " + name + "_child(parent) VALUES(7); END")
}

func TestFreshRealCommitSyntheticLostAckClearsExactMemoryAndMarker(t *testing.T) {
	t.Parallel()
	g := newRig16(t, nativeSeed)
	session := db.NewULID()
	g.renameSession(session)
	g.rt.PutSessionCursor(SessionCursor{Identity: core.AdapterIdentity{SessionID: session, BotID: "r2-bot", RunID: "r2-run", TurnID: "r2-turn", Generation: 1}, Revision: 5000})
	g.lostAck.Store(session, true)
	if err := g.retire(session); err != nil {
		t.Fatal(err)
	}
	if _, ok := g.rt.SessionCursorOf("r2-bot"); ok || g.rt.ExplicitRetireQuarantined("r2-bot") || g.sessions(session) != 0 {
		t.Fatal("a lost ack whose readback proves absence clears the cursor, the marker and the row")
	}
}

func TestFreshDroppedCallerKeepsSpawnBlockedUntilCommitOwnerFinishes(t *testing.T) {
	t.Parallel()
	g := newRig16(t, nativeSeed)
	session := db.NewULID()
	g.renameSession(session)
	prov := answers("unused")
	p := g.ports(prov)
	var tools atomic.Int32
	p.tools = countingTools{&tools}
	entered, release := g.hold("api_fresh_after_commit", session)
	ctx, cancel := context.WithCancel(context.Background())
	caller := go16(func() error {
		return g.native.ExplicitRetire(ctx, "r2-bot", FreshTarget{SessionID: session, Generation: 1})
	})
	await16(t, entered, "api_fresh_after_commit")
	cancel()
	if err := result16(t, caller, "dropped caller"); !errors.Is(err, RetireUnconfirmed) {
		t.Fatal(err)
	}
	spawn := go16(func() error { return g.rt.Spawn(context.Background(), p, r2Key) })
	pending16(t, spawn, "spawn behind the commit owner")
	if prov.sends.Load() != 0 || tools.Load() != 0 {
		t.Fatal("nothing is dispatched while the retire owner holds the gates")
	}
	release()
	if err := result16(t, spawn, "spawn"); err == nil {
		t.Fatal("the retired session's turn must not be admitted")
	}
	g.native.Close()
	if g.rt.ExplicitRetireQuarantined("r2-bot") || g.sessions(session) != 0 {
		t.Fatal("the tracked owner finishes the retirement")
	}
}

func TestFreshQuarantineRecoversOnlyAfterRestartStartupProof(t *testing.T) {
	t.Parallel()
	g := newRig16(t, nativeSeed)
	session := db.NewULID()
	g.renameSession(session)
	g.arm("api_fresh_after_commit", session, func() { panic("synthetic owner panic") })
	if err := g.retire(session); !errors.Is(err, RetireUnconfirmed) {
		t.Fatal(err)
	}
	if !g.rt.ExplicitRetireQuarantined("r2-bot") {
		t.Fatal("a panicked owner leaves the marker")
	}
	gate := NewStartupGate()
	restarted := New(Config{Store: g.store, Shutdown: g.ctx, Gate: gate})
	if restarted.Ready() {
		t.Fatal("a restarted runtime starts closed")
	}
	gate.Barrier(context.Background(), RecoverySteps{
		Recovery: &Recovery{Runtime: restarted, Store: g.store, StartupReady: func() bool { return false }},
		Bots:     func(context.Context) (bool, error) { return true, nil },
		Shutdown: func() bool { return false },
	})
	if !restarted.Ready() || restarted.ExplicitRetireQuarantined("r2-bot") {
		t.Fatal("the startup proof reopens the bot")
	}
}

func TestFreshShutdownBeforeCommitRollsBackAndKeepsMarker(t *testing.T) {
	t.Parallel()
	g := newRig16(t, nativeSeed)
	session := db.NewULID()
	g.renameSession(session)
	entered, release := g.hold("api_fresh_before_commit", session)
	task := go16(func() error { return g.retire(session) })
	await16(t, entered, "api_fresh_before_commit")
	g.shutdown()
	release()
	if err := result16(t, task, "retire"); !errors.Is(err, RetireBusy) {
		t.Fatal(err)
	}
	if got := g.evidence(session); got != [2]int64{1, 1} || !g.rt.ExplicitRetireQuarantined("r2-bot") {
		t.Fatal("shutdown before commit rolls back and keeps the marker", got)
	}
}

func TestFreshCommitErrorTargetPresentKeepsQuarantine(t *testing.T) {
	t.Parallel()
	g := newRig16(t, nativeSeed)
	g.commitFault("fresh_present")
	prov := answers("unused")
	p := g.ports(prov)
	var tools atomic.Int32
	p.tools = countingTools{&tools}
	if err := g.retire("r2-session"); !errors.Is(err, RetireUnconfirmed) {
		t.Fatal(err)
	}
	if got := g.evidence("r2-session"); got != [2]int64{1, 1} || !g.rt.ExplicitRetireQuarantined("r2-bot") {
		t.Fatal("a failed commit with the target still present stays quarantined", got)
	}
	if err := g.rt.Spawn(context.Background(), p, r2Key); !errors.Is(err, stop.APIUnconfirmed) {
		t.Fatal(err)
	}
	if prov.sends.Load() != 0 || tools.Load() != 0 {
		t.Fatal("a quarantined bot dispatches nothing")
	}
}

func TestFreshCommitReadbackFaultQuarantinesOnlyTargetBot(t *testing.T) {
	t.Parallel()
	g := newRig16(t, nativeSeed)
	g.renameSession("fresh-readback")
	g.commitFault("fresh_fault")
	prov := answers("other bot answer")
	p := g.ports(prov)
	var tools atomic.Int32
	p.tools = countingTools{&tools}
	successor := SessionCursor{Identity: core.AdapterIdentity{SessionID: "readback-successor", BotID: "r2-bot", RunID: "successor-run", TurnID: "successor-turn", Generation: 2}, Revision: 1}
	g.arm("api_fresh_before_readback", "fresh-readback", func() {
		g.ddl("ALTER TABLE api_bot_sessions RENAME TO fresh_unavailable_sessions")
		g.rt.PutSessionCursor(successor)
	})
	if err := g.retire("fresh-readback"); !errors.Is(err, RetireUnconfirmed) {
		t.Fatal(err)
	}
	if !g.rt.ExplicitRetireQuarantined("r2-bot") {
		t.Fatal("an unreadable readback stays quarantined")
	}
	if err := g.rt.Spawn(context.Background(), p, r2Key); !errors.Is(err, stop.APIUnconfirmed) {
		t.Fatal(err)
	}
	if prov.sends.Load() != 0 || tools.Load() != 0 {
		t.Fatal("a quarantined bot dispatches nothing")
	}
	if cur, ok := g.rt.SessionCursorOf("r2-bot"); !ok || cur != successor {
		t.Fatal("the successor cursor is left alone")
	}
	g.ddl("ALTER TABLE fresh_unavailable_sessions RENAME TO api_bot_sessions")
	other := g.addBot("other-bot", "other-run", "other-turn", "other-conv", "fixture")
	if err := g.rt.Spawn(context.Background(), p, other); err != nil {
		t.Fatal(err)
	}
	g.waitTurn("other-turn", "completed")
	if prov.sends.Load() != 1 {
		t.Fatal("only the other bot dispatches")
	}
}

func TestFreshPanickedOwnerKeepsQuarantine(t *testing.T) {
	t.Parallel()
	g := newRig16(t, nativeSeed)
	g.renameSession("fresh-panic")
	g.arm("api_fresh_after_commit", "fresh-panic", func() { panic("synthetic owner panic") })
	if err := g.retire("fresh-panic"); !errors.Is(err, RetireUnconfirmed) {
		t.Fatal(err)
	}
	if !g.rt.ExplicitRetireQuarantined("r2-bot") {
		t.Fatal("a panicked owner leaves the marker")
	}
	if err := g.rt.Spawn(context.Background(), g.ports(answers("unused")), r2Key); !errors.Is(err, stop.APIUnconfirmed) {
		t.Fatal(err)
	}
}
