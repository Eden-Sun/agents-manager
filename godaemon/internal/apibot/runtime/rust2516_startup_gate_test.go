package runtime

import (
	"context"
	"errors"
	"reflect"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

const seedNoAPI16 = `
INSERT INTO projects(id,path,label,created_at) VALUES('p','/test','p','2026-01-01T00:00:00.000Z');
INSERT INTO bots(id,project_id,name,kind,hook_token,created_at) VALUES('cli','p','cli','claude','fake','2026-01-01T00:00:00.000Z');
`

type boot16 struct {
	rt   *Runtime
	gate *StartupGate
	g    *rig16
}

func (g *rig16) restart() *boot16 {
	gate := NewStartupGate()
	return &boot16{rt: New(Config{Store: g.store, Shutdown: g.ctx, Gate: gate}), gate: gate, g: g}
}

func (b *boot16) recovery() *Recovery {
	return &Recovery{Runtime: b.rt, Store: b.g.store, StartupReady: func() bool { return false }}
}

func (b *boot16) barrier() bool {
	b.gate.Barrier(context.Background(), RecoverySteps{
		Recovery: b.recovery(),
		Bots:     func(ctx context.Context) (bool, error) { return HasAPIBots(ctx, b.g.store) },
		Shutdown: b.rt.ShuttingDown,
	})
	return b.rt.Ready()
}

func (g *rig16) apiBotRow(id string, deleted bool) {
	var at any
	if deleted {
		at = db.Now()
	}
	g.exec("INSERT INTO bots(id,project_id,name,kind,hook_token,created_at,deleted_at) VALUES(?,'p',?,'claude-api','fake',?,?)", id, id, db.Now(), at)
}

func (g *rig16) expiredSession(id, bot string, expires string) {
	g.exec("INSERT INTO api_bot_sessions(id,bot_id,generation,checkpoint_json,created_at,updated_at,expires_at) VALUES(?,?,1,'{}',?,?,?)", id, bot, db.Now(), db.Now(), expires)
}

func (g *rig16) attempts() []string {
	rows, err := g.raw.Query("SELECT id||'|'||state||'|'||COALESCE(session_id,'-')||'|'||COALESCE(estimated_microusd,'-')||'|'||reserved_microusd FROM api_bot_attempts ORDER BY id")
	if err != nil {
		g.t.Fatal(err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var s string
		if err := rows.Scan(&s); err != nil {
			g.t.Fatal(err)
		}
		out = append(out, s)
	}
	return out
}

func TestD3B2NoAPIBootOpensGateWithoutAPITables(t *testing.T) {
	t.Parallel()
	g := newRig16(t, seedNoAPI16)
	boot := g.restart()
	g.ddl("DROP TABLE api_bot_join_receipts")
	if boot.rt.Ready() {
		t.Fatal("a boot starts closed")
	}
	if !boot.barrier() {
		t.Fatal("a confirmed no-API boot must open admission")
	}
}

func TestD3B2QuarantineKeepsCLIReadyAndRefusesStopBeforeCAS(t *testing.T) {
	t.Parallel()
	g := newRig16(t, seedNoAPI16)
	g.apiBotRow("api", false)
	g.exec("INSERT INTO runs(id,bot_id,state,started_at) VALUES('api-run','api','running',?)", db.Now())
	g.gate.state.Store(gatePending)
	g.ddl("DROP TABLE api_bot_join_receipts")
	g.gate.Barrier(context.Background(), RecoverySteps{
		Recovery: &Recovery{Runtime: g.rt, Store: g.store, StartupReady: func() bool { return false }},
		Bots:     func(ctx context.Context) (bool, error) { return HasAPIBots(ctx, g.store) },
		Shutdown: g.rt.ShuttingDown,
	})
	if g.rt.Ready() {
		t.Fatal("an unreadable receipt table quarantines the API gate")
	}
	_, err := g.stopBot("api")
	var lc *ports.LcError
	if !errors.As(err, &lc) || lc.Kind != ports.LcUnavailable || lc.Body["error"] != "api_startup_quarantined" {
		t.Fatal(err)
	}
	if g.text("SELECT state FROM runs WHERE id='api-run'") != "running" {
		t.Fatal("the refusal comes before the stop CAS")
	}
}

func TestD3B2BootBarrierOpensWithAnAPIBotAndNothingToRecover(t *testing.T) {
	t.Parallel()
	g := newRig16(t, seedNoAPI16)
	g.apiBotRow("stack-api", false)
	if !g.restart().barrier() {
		t.Fatal("an API bot with nothing to recover opens the gate")
	}
}

func TestD3B2DeletedAPIBotPreventsUnsafeFastNoopAndShutdownStaysClosed(t *testing.T) {
	t.Parallel()
	g := newRig16(t, seedNoAPI16)
	g.apiBotRow("d3b2-deleted", true)
	g.ddl("DROP TABLE api_bot_join_receipts")
	if g.restart().barrier() {
		t.Fatal("a soft-deleted API bot still requires recovery")
	}
	second := g.restart()
	g.shutdown()
	if second.barrier() {
		t.Fatal("a boot that is shutting down stays closed")
	}
}

func TestD3B2BotsReadErrorQuarantinesUntilTheNextBoot(t *testing.T) {
	t.Parallel()
	g := newRig16(t, seedNoAPI16)
	boot := g.restart()
	g.ddl("ALTER TABLE bots RENAME TO d3b2_hidden_bots")
	if boot.barrier() {
		t.Fatal("an unreadable bots table quarantines")
	}
	g.ddl("ALTER TABLE d3b2_hidden_bots RENAME TO bots")
	if boot.barrier() {
		t.Fatal("quarantine requires a fresh daemon boot")
	}
}

func TestR1NoAPIBotDoesNotReadAnyPrivateTable(t *testing.T) {
	t.Parallel()
	g := newRig16(t, seedNoAPI16)
	boot := g.restart()
	for _, table := range []string{"api_bot_join_receipts", "api_bot_attempts", "api_bot_sessions"} {
		g.ddl("DROP TABLE " + table)
	}
	if !boot.barrier() {
		t.Fatal("no API bot means no private table is read")
	}
}

func TestR1PruneFailureRollsBackAndQuarantines(t *testing.T) {
	t.Parallel()
	g := newRig16(t, seedNoAPI16)
	g.apiBotRow("r1-f-bot", false)
	g.expiredSession("r1-f-session", "r1-f-bot", db.IsoIn(-60))
	g.exec("INSERT INTO api_bot_attempts(id,session_id,bot_id,generation,ordinal,request_hash,requested_speed,state,reserved_microusd,pricing_version,created_at) VALUES('r1-f-attempt','r1-f-session','r1-f-bot',1,0,'fixture','standard','reserved',123,'fixture',?)", db.Now())
	g.ddl("CREATE TRIGGER r1_reject_delete BEFORE DELETE ON api_bot_sessions BEGIN SELECT RAISE(ABORT,'fixture'); END")
	boot := g.restart()
	if got := boot.recovery().Prune(context.Background()); got != "api_startup_retention_storage" {
		t.Fatal(got)
	}
	if boot.barrier() {
		t.Fatal("a failed prune quarantines")
	}
	if got := g.attempts(); !reflect.DeepEqual(got, []string{"r1-f-attempt|reserved|r1-f-session|-|123"}) || g.sessions("r1-f-session") != 1 {
		t.Fatal("the failed prune rolls back", got)
	}
}

func TestR1PrunePreservesAccountingAndHandlesSoftDeletedBots(t *testing.T) {
	t.Parallel()
	g := newRig16(t, seedNoAPI16)
	now := db.Now()
	for _, bot := range []string{"r1-exp", "r1-soft", "r1-live"} {
		g.apiBotRow(bot, bot == "r1-soft")
		expires := db.IsoIn(3600)
		if bot == "r1-exp" {
			expires = db.IsoIn(-60)
		}
		g.expiredSession(bot+"-session", bot, expires)
	}
	g.exec("INSERT INTO runs(id,bot_id,state,started_at) VALUES('r1-old-run','r1-live','exited',?)", now)
	g.exec("INSERT INTO conversations(id,bot_id,created_at) VALUES('r1-old-conv','r1-live',?)", now)
	g.exec("INSERT INTO turns(id,conversation_id,run_id,origin,status,delivery,created_at) VALUES('r1-old-turn','r1-old-conv','r1-old-run','web','failed','ok',?)", now)
	g.exec("INSERT INTO api_bot_join_receipts(session_id,bot_id,run_id,turn_id,generation,revision,outcome,state,created_at,processed_at) VALUES('r1-live-session','r1-live','r1-old-run','r1-old-turn',1,0,'failed','fenced',?,?)", now, now)
	for _, a := range []struct {
		id, state string
		estimate  any
	}{{"r1-reserved", "reserved", nil}, {"r1-recorded", "recorded", int64(44)}, {"r1-failed", "failed", nil}, {"r1-unknown", "unknown", nil}} {
		g.exec("INSERT INTO api_bot_attempts(id,session_id,bot_id,generation,ordinal,request_hash,requested_speed,state,reserved_microusd,estimated_microusd,pricing_version,created_at) VALUES(?,'r1-exp-session','r1-exp',1,?,'fixture','standard',?,123,?,'fixture',?)",
			a.id, len(a.id), a.state, a.estimate, now)
	}
	g.exec("INSERT INTO api_bot_attempts(id,session_id,bot_id,generation,ordinal,request_hash,requested_speed,state,reserved_microusd,pricing_version,created_at) VALUES('r1-null',NULL,'r1-live',1,0,'fixture','standard','reserved',321,'fixture',?)", now)
	if !g.restart().barrier() {
		t.Fatal("the barrier opens after pruning")
	}
	if g.count("SELECT count(*) FROM api_bot_sessions") != 1 || g.sessions("r1-live-session") != 1 {
		t.Fatal("only the live bot's unexpired session stays")
	}
	if g.count("SELECT count(*) FROM api_bot_join_receipts WHERE session_id='r1-live-session' AND state='fenced'") != 1 {
		t.Fatal("a non-candidate fenced receipt neither blocks nor is removed")
	}
	want := []string{"r1-failed|failed|-|-|123", "r1-null|unknown|-|-|321", "r1-recorded|recorded|-|44|123", "r1-reserved|unknown|-|-|123", "r1-unknown|unknown|-|-|123"}
	rows := g.attempts()
	if !reflect.DeepEqual(rows, want) {
		t.Fatal(rows)
	}
	if !g.restart().barrier() || !reflect.DeepEqual(g.attempts(), rows) {
		t.Fatal("a second boot changes nothing")
	}
}

func TestR1GuardReadErrorIsNotEmptyReceipts(t *testing.T) {
	t.Parallel()
	g := newRig16(t, seedNoAPI16)
	g.ddl("ALTER TABLE api_bot_join_receipts RENAME TO r1_hidden_receipts")
	if _, err := db.APIBotPruneUnlessUnresolved(context.Background(), g.store); err == nil {
		t.Fatal("an unreadable receipt table is an error, not an empty set")
	}
}

func TestR1PruneCommitFailureNeverOpensAPIGate(t *testing.T) {
	t.Parallel()
	g := newRig16(t, seedNoAPI16)
	g.apiBotRow("r1-c-bot", false)
	g.expiredSession("r1-c-session", "r1-c-bot", db.IsoIn(-60))
	g.commitFault("r1")
	if g.restart().barrier() {
		t.Fatal("a prune whose commit fails never opens the gate")
	}
}
