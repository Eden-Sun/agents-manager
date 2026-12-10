package runtime

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/appstate"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/testdb"
)

const retentionSeed = `INSERT INTO projects(id,path,label,created_at) VALUES('p','/test','p','2026-01-01T00:00:00.000Z');`

type retentionRig struct {
	*rig
	raw   *sql.DB
	locks *appstate.BotLocks
	races sync.Map
}

func newRetentionRig(t *testing.T) *retentionRig {
	t.Helper()
	store, path := testdb.ShadowStore(t, retentionSeed)
	raw, err := sql.Open("sqlite", "file:"+path+"?_pragma=busy_timeout(10000)&_pragma=foreign_keys(1)")
	if err != nil {
		t.Fatal(err)
	}
	raw.SetMaxOpenConns(1)
	t.Cleanup(func() { raw.Close() })
	g := &retentionRig{raw: raw, locks: appstate.NewBotLocks()}
	g.rig = newRig(t, func(c *Config) {
		c.Store = store
		c.Race = func(point, id string) {
			if fn, ok := g.races.Load(point + "|" + id); ok {
				fn.(func())()
			}
		}
	})
	g.store = store
	return g
}

func retentionBase(t *testing.T, revision int) *retentionRig {
	t.Helper()
	g := newRetentionRig(t)
	now := db.Now()
	g.exec("INSERT INTO bots(id,project_id,name,kind,hook_token,created_at) VALUES('r2-bot','p','r2-bot','claude-api','fake',?)", now)
	g.exec("INSERT INTO runs(id,bot_id,state,started_at) VALUES('r2-run','r2-bot','exited',?)", now)
	g.exec("INSERT INTO conversations(id,bot_id,created_at) VALUES('r2-conv','r2-bot',?)", now)
	g.exec("INSERT INTO turns(id,conversation_id,run_id,origin,status,delivery,created_at) VALUES('r2-turn','r2-conv','r2-run','web','completed','ok',?)", now)
	g.exec("INSERT INTO api_bot_sessions(id,bot_id,owner_run_id,owner_turn_id,generation,revision,checkpoint_json,created_at,updated_at,expires_at) VALUES('r2-session','r2-bot','r2-run','r2-turn',1,?,'{}',?,?,?)", revision, now, now, db.IsoIn(-60))
	g.exec("INSERT INTO api_bot_join_receipts(session_id,bot_id,run_id,turn_id,generation,revision,outcome,final_text,state,created_at,processed_at) VALUES('r2-session','r2-bot','r2-run','r2-turn',1,?,'completed','fixture','applied',?,?)", revision, now, now)
	g.exec("INSERT INTO messages(id,conversation_id,turn_id,role,content,source,created_at) VALUES('r2-message','r2-conv','r2-turn','assistant','fixture','transcript',?)", now)
	return g
}

func retentionFixture(t *testing.T) *retentionRig { return retentionBase(t, 5000) }

func (g *retentionRig) ddl(stmt string) {
	g.t.Helper()
	if _, err := g.raw.Exec(stmt); err != nil {
		g.t.Fatal(err)
	}
}

func (g *retentionRig) rawExec(stmt string, args ...any) {
	g.t.Helper()
	if _, err := g.raw.Exec(stmt, args...); err != nil {
		g.t.Fatal(err)
	}
}

func (g *retentionRig) scalar(query string, args ...any) string {
	g.t.Helper()
	var v sql.NullString
	if err := g.raw.QueryRow(query, args...).Scan(&v); err != nil {
		g.t.Fatal(err)
	}
	return v.String
}

func (g *retentionRig) sessions() string {
	return g.scalar("SELECT count(*) FROM api_bot_sessions WHERE id='r2-session'")
}

func (g *retentionRig) scanBudget(d time.Duration) {
	g.t.Helper()
	if err := RetentionScanOnce(db.WithWriteTxBudget(context.Background(), d), g.rt, g.store, g.locks); err != nil {
		g.t.Fatal(err)
	}
}

func (g *retentionRig) scanOK() {
	g.t.Helper()
	if err := RetentionScanOnce(context.Background(), g.rt, g.store, g.locks); err != nil {
		g.t.Fatal(err)
	}
}

func TestR2RetentionRemovesExpiredProvenSession(t *testing.T) {
	t.Parallel()
	g := retentionBase(t, 1)
	g.scanOK()
	if g.sessions() != "0" {
		t.Fatal("a proven expired session must be removed")
	}
}

func TestR2InconsistentAndUnresolvedEvidenceNeverPrunes(t *testing.T) {
	t.Parallel()
	for _, mutation := range []string{
		"UPDATE api_bot_join_receipts SET state='pending',processed_at=NULL",
		"UPDATE api_bot_join_receipts SET state='fenced'",
		"DELETE FROM api_bot_join_receipts",
		"UPDATE api_bot_join_receipts SET revision=4999",
		"UPDATE api_bot_join_receipts SET generation=2",
		"UPDATE messages SET content='wrong'",
		"UPDATE messages SET source='hook'",
		"UPDATE messages SET incomplete=1",
		"UPDATE messages SET rewound_at='2020-01-01T00:00:00Z'",
		"UPDATE api_bot_join_receipts SET outcome='failed',final_text=NULL",
		"UPDATE turns SET delivery='unknown'",
		"UPDATE runs SET state='running'",
	} {
		g := retentionFixture(t)
		g.exec(mutation)
		g.scanOK()
		if g.sessions() != "1" {
			t.Fatalf("unresolved fixture must remain: %s", mutation)
		}
	}
}

func TestR2ScopedLedgerPreservesOtherAttemptsAndHold(t *testing.T) {
	t.Parallel()
	g := retentionFixture(t)
	now := db.Now()
	for _, a := range []struct {
		id       string
		session  any
		state    string
		estimate any
		hold     int
	}{
		{"r2-reserved", "r2-session", "reserved", nil, 123},
		{"r2-recorded", "r2-session", "recorded", int64(44), 124},
		{"r2-failed", "r2-session", "failed", nil, 125},
		{"r2-unknown", "r2-session", "unknown", nil, 126},
		{"r2-null", nil, "reserved", nil, 127},
	} {
		g.exec("INSERT INTO api_bot_attempts(id,session_id,bot_id,generation,ordinal,request_hash,requested_speed,state,reserved_microusd,estimated_microusd,pricing_version,created_at) VALUES(?,?,'r2-bot',1,0,'fixture','standard',?,?,?,'fixture',?)", a.id, a.session, a.state, a.hold, a.estimate, now)
	}
	g.scanOK()
	if g.sessions() != "0" {
		t.Fatal("session kept")
	}
	got := g.scalar("SELECT group_concat(x, ',') FROM (SELECT id||':'||state||':'||COALESCE(estimated_microusd,'null')||':'||reserved_microusd AS x FROM api_bot_attempts ORDER BY id)")
	want := "r2-failed:failed:null:125,r2-null:reserved:null:127,r2-recorded:recorded:44:124,r2-reserved:unknown:null:123,r2-unknown:unknown:null:126"
	if got != want {
		t.Fatalf("got %s\nwant %s", got, want)
	}
	if g.scalar("SELECT count(*) FROM messages WHERE id='r2-message'") != "1" {
		t.Fatal("assistant message removed")
	}
}

func TestR2NoAPIDoesNotReadPrivateTables(t *testing.T) {
	t.Parallel()
	g := newRetentionRig(t)
	for _, table := range []string{"api_bot_join_receipts", "api_bot_attempts", "api_bot_sessions"} {
		g.ddl("DROP TABLE " + table)
	}
	g.scanOK()
}

func TestR2CommitErrorIsNotReportedAsSuccess(t *testing.T) {
	t.Parallel()
	g := retentionFixture(t)
	g.ddl("CREATE TABLE r2_parent(id INTEGER PRIMARY KEY)")
	g.ddl("CREATE TABLE r2_child(parent INTEGER REFERENCES r2_parent(id) DEFERRABLE INITIALLY DEFERRED)")
	g.ddl("CREATE TRIGGER r2_commit_fault AFTER DELETE ON api_bot_sessions BEGIN INSERT INTO r2_child(parent) VALUES(7); END")
	if err := RetentionScanOnce(context.Background(), g.rt, g.store, g.locks); err == nil {
		t.Fatal("commit error reported as success")
	}
	if g.sessions() != "1" {
		t.Fatal("failed commit removed the session")
	}
}

func seedHistory(g *retentionRig, last int) {
	now := db.Now()
	g.rawExec(fmt.Sprintf("WITH RECURSIVE n(x) AS (VALUES(0) UNION ALL SELECT x+1 FROM n WHERE x<%d) INSERT INTO turns(id,conversation_id,run_id,origin,status,delivery,created_at) SELECT printf('h%%04d',x),'r2-conv','r2-run','web','completed','ok',? FROM n", last), now)
	g.rawExec("INSERT INTO api_bot_join_receipts(session_id,bot_id,run_id,turn_id,generation,revision,outcome,final_text,state,created_at,processed_at) SELECT 'r2-session','r2-bot','r2-run',t.id,1,CAST(substr(t.id,2) AS INTEGER),'completed','fixture','applied',?,? FROM turns t WHERE t.id LIKE 'h%'", now, now)
	g.rawExec("INSERT INTO messages(id,conversation_id,turn_id,role,content,source,created_at) SELECT 'm-'||t.id,'r2-conv',t.id,'assistant','fixture','transcript',? FROM turns t WHERE t.id LIKE 'h%'", now)
}

func TestR2MoreThan4096ReceiptsIsRetained(t *testing.T) {
	t.Parallel()
	g := retentionFixture(t)
	seedHistory(g, 4095)
	g.scanBudget(30 * time.Second)
	if g.sessions() != "1" || g.scalar("SELECT count(*) FROM api_bot_join_receipts WHERE session_id='r2-session'") != "4097" {
		t.Fatal("evidence over the bound must keep the session")
	}
}

func TestR2Exactly4096ReceiptsCanBeProven(t *testing.T) {
	t.Parallel()
	g := retentionFixture(t)
	seedHistory(g, 4094)
	g.scanBudget(30 * time.Second)
	if g.sessions() != "0" {
		t.Fatal("4096 receipts must be provable")
	}
}

func TestR2AppliedHistoryIsValidatedAndOrdered(t *testing.T) {
	t.Parallel()
	for _, rev := range []int{2, 5000, 5001} {
		g := retentionFixture(t)
		now := db.Now()
		g.exec("INSERT INTO turns(id,conversation_id,run_id,origin,status,delivery,created_at) VALUES('r2-old-turn','r2-conv','r2-run','web','failed','ok',?)", now)
		g.exec("INSERT INTO api_bot_join_receipts(session_id,bot_id,run_id,turn_id,generation,revision,outcome,state,created_at,processed_at) VALUES('r2-session','r2-bot','r2-run','r2-old-turn',1,?,'failed','applied',?,?)", rev, now, now)
		g.scanOK()
		want := "1"
		if rev == 2 {
			want = "0"
		}
		if g.sessions() != want {
			t.Fatalf("revision %d: sessions=%s", rev, g.sessions())
		}
	}
}

func TestR2KeysetCrossesPagesAndDoesNotTouchCLI(t *testing.T) {
	t.Parallel()
	g := newRetentionRig(t)
	now := db.Now()
	g.exec("WITH RECURSIVE n(x) AS (VALUES(0) UNION ALL SELECT x+1 FROM n WHERE x<64) INSERT INTO bots(id,project_id,name,kind,hook_token,created_at) SELECT printf('b%03d',x),'p',printf('bot-%03d',x),'claude-api','fake',? FROM n", now)
	g.exec("INSERT INTO runs(id,bot_id,state,started_at) SELECT 'r-'||id,id,'exited',? FROM bots WHERE id LIKE 'b___'", now)
	g.exec("INSERT INTO conversations(id,bot_id,created_at) SELECT 'c-'||id,id,? FROM bots WHERE id LIKE 'b___'", now)
	g.exec("INSERT INTO turns(id,conversation_id,run_id,origin,status,delivery,created_at) SELECT 't-'||id,'c-'||id,'r-'||id,'web','failed','ok',? FROM bots WHERE id LIKE 'b___'", now)
	g.exec("INSERT INTO api_bot_sessions(id,bot_id,owner_run_id,owner_turn_id,generation,revision,checkpoint_json,created_at,updated_at,expires_at) SELECT 's-'||id,id,'r-'||id,'t-'||id,1,1,'{}',?,?,? FROM bots WHERE id LIKE 'b___'", now, now, db.IsoIn(-60))
	g.exec("INSERT INTO api_bot_join_receipts(session_id,bot_id,run_id,turn_id,generation,revision,outcome,state,created_at,processed_at) SELECT 's-'||id,id,'r-'||id,'t-'||id,1,1,'failed','applied',?,? FROM bots WHERE id LIKE 'b___'", now, now)
	g.exec("INSERT INTO bots(id,project_id,name,kind,hook_token,created_at) VALUES('r2-cli','p','r2-cli','claude','fake',?)", now)
	g.scanOK()
	if n := g.scalar("SELECT count(*) FROM api_bot_sessions WHERE id LIKE 's-b%'"); n != "0" {
		t.Fatalf("remaining=%s", n)
	}
	if k := g.scalar("SELECT kind FROM bots WHERE id='r2-cli'"); k != "claude" {
		t.Fatal(k)
	}
	g.scanOK()
}

func TestR2RetentionWaitsForLifecycleBotLock(t *testing.T) {
	t.Parallel()
	g := retentionFixture(t)
	lock, err := g.locks.LockBot(context.Background(), "r2-bot")
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- RetentionScanOnce(context.Background(), g.rt, g.store, g.locks) }()
	select {
	case err := <-done:
		t.Fatalf("scan finished while the bot lock was held: %v", err)
	case <-time.After(200 * time.Millisecond):
	}
	if g.sessions() != "1" {
		t.Fatal("session removed under the bot lock")
	}
	lock.Unlock()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("scan did not resume after the lock was released")
	}
	if g.sessions() != "0" {
		t.Fatal("session kept after the lock was released")
	}
}

func TestR2ProofReadErrorPreservesSessionAndReceipt(t *testing.T) {
	t.Parallel()
	g := retentionFixture(t)
	g.ddl("ALTER TABLE messages RENAME TO r2_missing_messages")
	g.scanOK()
	if g.sessions() != "1" || g.scalar("SELECT count(*) FROM api_bot_join_receipts WHERE session_id='r2-session'") != "1" {
		t.Fatal("proof read error must keep session and receipt")
	}
}

func TestR2ClosedStartupGateNeverPrunes(t *testing.T) {
	t.Parallel()
	g := retentionFixture(t)
	closed := New(Config{Store: g.store, Shutdown: context.Background(), Gate: NewStartupGate(), ShutdownJoinTimeout: 300 * time.Millisecond})
	if err := RetentionScanOnce(context.Background(), closed, g.store, g.locks); err != nil {
		t.Fatal(err)
	}
	if g.sessions() != "1" {
		t.Fatal("closed startup gate pruned a session")
	}
}

func TestR2ChangedExpiryOrRestoreInvalidatesCandidateFence(t *testing.T) {
	t.Parallel()
	for _, changed := range []string{"expiry", "restore"} {
		g := retentionFixture(t)
		run := db.NewULID()
		g.exec("INSERT INTO runs(id,bot_id,state,started_at) VALUES(?,'r2-bot','exited',?)", run, db.Now())
		g.exec("UPDATE turns SET run_id=? WHERE id='r2-turn'", run)
		g.exec("UPDATE api_bot_sessions SET owner_run_id=? WHERE id='r2-session'", run)
		g.exec("UPDATE api_bot_join_receipts SET run_id=? WHERE session_id='r2-session'", run)
		if changed == "restore" {
			g.exec("UPDATE api_bot_sessions SET expires_at=? WHERE id='r2-session'", db.IsoIn(3600))
			g.exec("UPDATE bots SET deleted_at=? WHERE id='r2-bot'", db.Now())
		}
		entered, release := make(chan struct{}), make(chan struct{})
		g.races.Store("api_retention_before_tx|"+run, func() { close(entered); <-release })
		done := make(chan error, 1)
		go func() { done <- RetentionScanOnce(context.Background(), g.rt, g.store, g.locks) }()
		select {
		case <-entered:
		case <-time.After(10 * time.Second):
			t.Fatal("scan never reached the transaction")
		}
		if changed == "expiry" {
			g.exec("UPDATE api_bot_sessions SET expires_at=? WHERE id='r2-session'", db.IsoIn(3600))
		} else {
			g.exec("UPDATE bots SET deleted_at=NULL WHERE id='r2-bot'")
		}
		close(release)
		if err := <-done; err != nil {
			t.Fatal(err)
		}
		if g.sessions() != "1" {
			t.Fatalf("%s: stale candidate deleted the session", changed)
		}
	}
}

func TestR2ProofRejectsDuplicateAssistantAndWrongOwner(t *testing.T) {
	t.Parallel()
	for _, mutation := range []string{"duplicate", "owner"} {
		g := retentionFixture(t)
		if mutation == "duplicate" {
			g.exec("INSERT INTO messages(id,conversation_id,turn_id,role,content,source,created_at) VALUES('r2-extra','r2-conv','r2-turn','assistant','fixture','transcript',?)", db.Now())
		} else {
			g.exec("UPDATE api_bot_sessions SET owner_turn_id=NULL WHERE id='r2-session'")
		}
		g.scanOK()
		if g.sessions() != "1" || g.scalar("SELECT count(*) FROM api_bot_join_receipts WHERE session_id='r2-session'") != "1" {
			t.Fatal(mutation)
		}
	}
}

func TestR2FailedFirstScanIsRetriedAfterStorageRepair(t *testing.T) {
	t.Parallel()
	g := retentionFixture(t)
	g.ddl("ALTER TABLE messages RENAME TO r2_missing_messages")
	g.scanOK()
	if g.sessions() != "1" {
		t.Fatal("broken storage pruned")
	}
	g.ddl("ALTER TABLE r2_missing_messages RENAME TO messages")
	g.scanOK()
	if g.sessions() != "0" {
		t.Fatal("a later scan retries durable eligibility")
	}
}

func TestR2UnresolvedReceiptRetainsAllLedgerAndMessageData(t *testing.T) {
	t.Parallel()
	for _, state := range []string{"pending", "fenced"} {
		g := retentionFixture(t)
		g.exec("INSERT INTO api_bot_attempts(id,session_id,bot_id,generation,ordinal,request_hash,requested_speed,state,reserved_microusd,pricing_version,created_at) VALUES('r2-hold','r2-session','r2-bot',1,0,'fixture','standard','reserved',123,'fixture',?)", db.Now())
		g.exec("UPDATE api_bot_join_receipts SET state=?,processed_at=CASE WHEN ?='pending' THEN NULL ELSE processed_at END", state, state)
		g.scanOK()
		if g.sessions() != "1" || g.scalar("SELECT state FROM api_bot_join_receipts WHERE session_id='r2-session'") != state {
			t.Fatal(state)
		}
		if got := g.scalar("SELECT state||':'||COALESCE(estimated_microusd,'null')||':'||reserved_microusd||':'||COALESCE(session_id,'null') FROM api_bot_attempts WHERE id='r2-hold'"); got != "reserved:null:123:r2-session" {
			t.Fatalf("%s: %s", state, got)
		}
		if g.scalar("SELECT content FROM messages WHERE id='r2-message'") != "fixture" {
			t.Fatal(state)
		}
	}
}

func TestR2FailedTurnWithAssistantIsNotDeletable(t *testing.T) {
	t.Parallel()
	g := retentionFixture(t)
	now := db.Now()
	g.exec("INSERT INTO turns(id,conversation_id,run_id,origin,status,delivery,created_at) VALUES('r2-failed-turn','r2-conv','r2-run','web','failed','ok',?)", now)
	g.exec("INSERT INTO messages(id,conversation_id,turn_id,role,content,source,created_at) VALUES('r2-failed-message','r2-conv','r2-failed-turn','assistant','fixture','transcript',?)", now)
	g.exec("UPDATE api_bot_sessions SET owner_turn_id='r2-failed-turn' WHERE id='r2-session'")
	g.exec("UPDATE api_bot_join_receipts SET turn_id='r2-failed-turn',outcome='failed',final_text=NULL WHERE session_id='r2-session'")
	g.scanOK()
	if g.sessions() != "1" {
		t.Fatal("failed turn with an assistant message was deleted")
	}
}

func TestR2BotKindReadErrorFailsClosed(t *testing.T) {
	t.Parallel()
	g := retentionFixture(t)
	g.ddl("ALTER TABLE bots RENAME TO r2_missing_bots")
	if err := RetentionScanOnce(context.Background(), g.rt, g.store, g.locks); err == nil {
		t.Fatal("bot kind read error must fail")
	}
	if g.sessions() != "1" || g.scalar("SELECT count(*) FROM api_bot_join_receipts WHERE session_id='r2-session'") != "1" {
		t.Fatal("fail-closed scan changed data")
	}
}

func TestR2HistoryIdentityAndMixedPendingPreserveSession(t *testing.T) {
	t.Parallel()
	for _, fault := range []string{"bot", "run", "conversation", "pending"} {
		g := retentionFixture(t)
		now := db.Now()
		g.exec("INSERT INTO bots(id,project_id,name,kind,hook_token,created_at) VALUES('r2-other','p','other','claude-api','fake',?)", now)
		g.exec("INSERT INTO runs(id,bot_id,state,started_at) VALUES('r2-other-run','r2-bot','exited',?)", now)
		g.exec("INSERT INTO conversations(id,bot_id,created_at) VALUES('r2-other-conv','r2-other',?)", now)
		conversation, bot, run, state := "r2-conv", "r2-bot", "r2-run", "applied"
		switch fault {
		case "conversation":
			conversation = "r2-other-conv"
		case "bot":
			bot = "r2-other"
		case "run":
			run = "r2-other-run"
		case "pending":
			state = "pending"
		}
		var processed any = now
		if state == "pending" {
			processed = nil
		}
		g.exec("INSERT INTO turns(id,conversation_id,run_id,origin,status,delivery,created_at) VALUES('r2-history',?,'r2-run','web','failed','ok',?)", conversation, now)
		g.exec("INSERT INTO api_bot_join_receipts(session_id,bot_id,run_id,turn_id,generation,revision,outcome,state,created_at,processed_at) VALUES('r2-session',?,?,'r2-history',1,2,'failed',?,?,?)", bot, run, state, now, processed)
		g.scanOK()
		if g.sessions() != "1" || g.scalar("SELECT count(*) FROM api_bot_join_receipts WHERE session_id='r2-session'") != "2" {
			t.Fatal(fault)
		}
	}
}

func TestRetentionScanSQLAndReasonsMatchRust(t *testing.T) {
	raw, err := os.ReadFile("../../../../daemon/src/api_bot/retention.rs")
	if err != nil {
		t.Fatal(err)
	}
	src := string(raw)
	if !strings.Contains(src, `"SELECT EXISTS(SELECT 1 FROM bots WHERE kind IN ", crate::config::api_kinds_sql!(), ")"`) {
		t.Fatal("api bot existence query drifted")
	}
	if sqlHasAPIBots != "SELECT EXISTS(SELECT 1 FROM bots WHERE kind IN ('claude-api','openai-api'))" {
		t.Fatal(sqlHasAPIBots)
	}
	for _, s := range []string{`"api_retention_before_tx"`, `reason="api_retention_busy"`, `reason="api_retention_inconsistent"`, `"api_retention_no_receipt"`, `"API retention deferred"`, "retention_candidates(", "retention_delete_on(", "page.len() < 64"} {
		if !strings.Contains(src, s) {
			t.Fatalf("retention.rs drifted: %s", s)
		}
	}
}
