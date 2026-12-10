package runtime

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/appstate"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/testdb"
)

const nativeSeed = `
INSERT INTO projects(id,path,label,created_at) VALUES('p','/test','p','2026-01-01T00:00:00.000Z');
INSERT INTO bots(id,project_id,name,kind,hook_token,created_at) VALUES('r2-bot','p','r2-bot','claude-api','fake','2026-01-01T00:00:00.000Z');
INSERT INTO runs(id,bot_id,state,started_at) VALUES('r2-run','r2-bot','exited','2026-01-01T00:00:00.000Z');
INSERT INTO conversations(id,bot_id,created_at) VALUES('r2-conv','r2-bot','2026-01-01T00:00:00.000Z');
INSERT INTO turns(id,conversation_id,run_id,origin,status,delivery,created_at) VALUES('r2-turn','r2-conv','r2-run','web','completed','ok','2026-01-01T00:00:00.000Z');
INSERT INTO api_bot_sessions(id,bot_id,owner_run_id,owner_turn_id,generation,revision,checkpoint_json,created_at,updated_at,expires_at) VALUES('r2-session','r2-bot','r2-run','r2-turn',1,5000,'{}','2026-01-01T00:00:00.000Z','2026-01-01T00:00:00.000Z','2020-01-01T00:00:00.000Z');
INSERT INTO api_bot_join_receipts(session_id,bot_id,run_id,turn_id,generation,revision,outcome,final_text,state,created_at,processed_at) VALUES('r2-session','r2-bot','r2-run','r2-turn',1,5000,'completed','fixture','applied','2026-01-01T00:00:00.000Z','2026-01-01T00:00:00.000Z');
INSERT INTO messages(id,conversation_id,turn_id,role,content,source,created_at) VALUES('r2-message','r2-conv','r2-turn','assistant','fixture','transcript','2026-01-01T00:00:00.000Z');
`

type fakePreflight struct {
	mu        sync.Mutex
	connected bool
	limits    StartLimits
	reason    string
	sandbox   bool
	key       string
	calls     int
}

func (f *fakePreflight) HostConnected(context.Context, string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.connected
}

func (f *fakePreflight) Limits(context.Context, db.Bot) (StartLimits, string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls++
	return f.limits, f.reason
}

func (f *fakePreflight) SandboxAvailable(context.Context) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.sandbox
}

func (f *fakePreflight) KeyReady(context.Context, db.Bot, db.Project, StartLimits) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.key
}

type fakeStopper struct {
	store *db.CoreStore
	calls atomic.Int32
	err   error
}

func (s *fakeStopper) StopBotLocked(ctx context.Context, guard ports.BotLockGuard) (bool, error) {
	s.calls.Add(1)
	if s.err != nil {
		return false, s.err
	}
	return true, s.store.Write(ctx, func(q db.CoreConn) error {
		_, err := q.ExecContext(ctx, "UPDATE runs SET state='stopped', ended_at=? WHERE bot_id=? AND state IN ('starting','running','stopping')", db.Now(), guard.BotID())
		return err
	})
}

type nativeRig struct {
	*rig
	raw     *sql.DB
	native  *Native
	pre     *fakePreflight
	stopper *fakeStopper
	locks   *appstate.BotLocks
	races   sync.Map
	lostAck sync.Map
	pending sync.Map
}

func newNativeRig(t *testing.T) *nativeRig {
	t.Helper()
	store, path := testdb.ShadowStore(t, nativeSeed)
	raw, err := sql.Open("sqlite", "file:"+path+"?_pragma=busy_timeout(10000)&_pragma=foreign_keys(1)")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { raw.Close() })
	nr := &nativeRig{raw: raw, locks: appstate.NewBotLocks(), pre: &fakePreflight{limits: StartLimits{MaxOutputTokens: 8192, MaxTurnCostMicrousd: 5_000_000}, sandbox: true}}
	nr.rig = newRig(t, func(c *Config) {
		c.Store = store
		c.Race = func(point, id string) {
			if fn, ok := nr.races.Load(point + "|" + id); ok {
				fn.(func())()
			}
		}
	})
	nr.store = store
	nr.stopper = &fakeStopper{store: store}
	native, err := NewNative(NativeDeps{Runtime: nr.rt, Store: store, Locks: nr.locks, Stopper: nr.stopper, Preflight: nr.pre, Hooks: NativeHooks{
		LockPending: func(bot string) {
			if ch, ok := nr.pending.LoadAndDelete(bot); ok {
				close(ch.(chan struct{}))
			}
		},
		RetireLostAck: func(session string) bool {
			_, ok := nr.lostAck.LoadAndDelete(session)
			return ok
		},
	}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(native.Close)
	nr.native = native
	return nr
}

func (nr *nativeRig) ddl(query string) {
	nr.t.Helper()
	if _, err := nr.raw.Exec(query); err != nil {
		nr.t.Fatal(err)
	}
}

func (nr *nativeRig) count(query string, args ...any) int64 {
	nr.t.Helper()
	var n int64
	if err := nr.raw.QueryRow(query, args...).Scan(&n); err != nil {
		nr.t.Fatal(err)
	}
	return n
}

func (nr *nativeRig) sessions(id string) int64 {
	return nr.count("SELECT count(*) FROM api_bot_sessions WHERE id=?", id)
}

var r2Target = FreshTarget{SessionID: "r2-session", Generation: 1}

func TestFreshProvenUnexpiredSessionIsRetired(t *testing.T) {
	t.Parallel()
	nr := newNativeRig(t)
	nr.exec("UPDATE api_bot_sessions SET expires_at=? WHERE id='r2-session'", db.IsoIn(3600))
	if err := nr.native.ExplicitRetire(context.Background(), "r2-bot", r2Target); err != nil {
		t.Fatal(err)
	}
	if nr.sessions("r2-session") != 0 {
		t.Fatal("a proven exact target must be deleted even before expiry")
	}
}

func TestFreshPreservesCostAndPublicMessages(t *testing.T) {
	t.Parallel()
	nr := newNativeRig(t)
	now := db.Now()
	nr.exec("INSERT INTO api_bot_sessions(id,bot_id,generation,revision,checkpoint_json,created_at,updated_at,expires_at,retired_at) VALUES('fresh-other-session','r2-bot',1,1,'{}',?,?,?,?)", now, now, db.IsoIn(3600), now)
	for _, a := range []struct {
		id       string
		session  any
		state    string
		estimate any
		hold     int64
	}{
		{"fresh-reserved", "r2-session", "reserved", nil, 123},
		{"fresh-recorded", "r2-session", "recorded", int64(44), 124},
		{"fresh-failed", "r2-session", "failed", nil, 125},
		{"fresh-unknown", "r2-session", "unknown", nil, 126},
		{"fresh-null", nil, "reserved", nil, 127},
		{"fresh-other", "fresh-other-session", "reserved", nil, 128},
	} {
		nr.exec("INSERT INTO api_bot_attempts(id,session_id,bot_id,generation,ordinal,request_hash,requested_speed,state,reserved_microusd,estimated_microusd,pricing_version,created_at) VALUES(?,?,'r2-bot',1,0,'fixture','standard',?,?,?,'fixture',?)",
			a.id, a.session, a.state, a.hold, a.estimate, now)
	}
	if err := nr.native.ExplicitRetire(context.Background(), "r2-bot", r2Target); err != nil {
		t.Fatal(err)
	}
	rows, err := nr.raw.Query("SELECT id||'|'||state||'|'||COALESCE(estimated_microusd,'-')||'|'||reserved_microusd FROM api_bot_attempts ORDER BY id")
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for rows.Next() {
		var s string
		_ = rows.Scan(&s)
		got = append(got, s)
	}
	rows.Close()
	want := []string{"fresh-failed|failed|-|125", "fresh-null|reserved|-|127", "fresh-other|reserved|-|128", "fresh-recorded|recorded|44|124", "fresh-reserved|unknown|-|123", "fresh-unknown|unknown|-|126"}
	if len(got) != len(want) {
		t.Fatal(got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatal(got)
		}
	}
	if nr.count("SELECT count(*) FROM api_bot_join_receipts") != 0 || nr.count("SELECT count(*) FROM messages WHERE id='r2-message' AND content='fixture'") != 1 {
		t.Fatal("receipts go with the session; public messages stay")
	}
}

func TestFreshUnresolvedAndWrongTargetNeverDeletes(t *testing.T) {
	t.Parallel()
	for _, mutation := range []string{"pending", "fenced", "no_receipt", "wrong_revision", "wrong_text", "read_error", "wrong_generation", "missing_target"} {
		t.Run(mutation, func(t *testing.T) {
			t.Parallel()
			nr := newNativeRig(t)
			switch mutation {
			case "pending":
				nr.exec("UPDATE api_bot_join_receipts SET state='pending',processed_at=NULL")
			case "fenced":
				nr.exec("UPDATE api_bot_join_receipts SET state='fenced'")
			case "no_receipt":
				nr.exec("DELETE FROM api_bot_join_receipts")
			case "wrong_revision":
				nr.exec("UPDATE api_bot_join_receipts SET revision=4999")
			case "wrong_text":
				nr.exec("UPDATE messages SET content='different'")
			case "read_error":
				nr.ddl("ALTER TABLE messages RENAME TO fresh_missing_messages")
			}
			target := r2Target
			if mutation == "wrong_generation" {
				target.Generation = 2
			}
			if mutation == "missing_target" {
				target.SessionID = "missing"
			}
			if err := nr.native.ExplicitRetire(context.Background(), "r2-bot", target); err == nil {
				t.Fatal(mutation)
			}
			if nr.sessions("r2-session") != 1 {
				t.Fatal(mutation)
			}
		})
	}
}

func TestFreshCommitFaultIsUnconfirmedAndDoesNotChooseSuccessor(t *testing.T) {
	t.Parallel()
	nr := newNativeRig(t)
	nr.ddl("CREATE TABLE fresh_parent(id INTEGER PRIMARY KEY)")
	nr.ddl("CREATE TABLE fresh_child(parent INTEGER REFERENCES fresh_parent(id) DEFERRABLE INITIALLY DEFERRED)")
	nr.ddl("CREATE TRIGGER fresh_commit_fault AFTER DELETE ON api_bot_sessions BEGIN INSERT INTO fresh_child(parent) VALUES(7); END")
	if err := nr.native.ExplicitRetire(context.Background(), "r2-bot", r2Target); !errors.Is(err, RetireUnconfirmed) {
		t.Fatal(err)
	}
	if nr.sessions("r2-session") != 1 {
		t.Fatal("a failed commit keeps the session")
	}
}

func (nr *nativeRig) renameSession(to string) {
	nr.exec("DELETE FROM api_bot_join_receipts WHERE session_id='r2-session'")
	nr.exec("UPDATE api_bot_sessions SET id=? WHERE id='r2-session'", to)
	now := db.Now()
	nr.exec("INSERT INTO api_bot_join_receipts(session_id,bot_id,run_id,turn_id,generation,revision,outcome,final_text,state,created_at,processed_at) VALUES(?,'r2-bot','r2-run','r2-turn',1,5000,'completed','fixture','applied',?,?)", to, now, now)
}

func droppedCallerFinishes(t *testing.T, point string) {
	nr := newNativeRig(t)
	nr.renameSession("fresh-drop")
	entered, release := make(chan struct{}), make(chan struct{})
	nr.races.Store(point+"|fresh-drop", func() { close(entered); <-release })
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		done <- nr.native.ExplicitRetire(ctx, "r2-bot", FreshTarget{SessionID: "fresh-drop", Generation: 1})
	}()
	select {
	case <-entered:
	case <-time.After(10 * time.Second):
		t.Fatal("never reached " + point)
	}
	cancel()
	if err := <-done; !errors.Is(err, RetireUnconfirmed) {
		t.Fatal("a dropped caller only learns the outcome is unconfirmed", err)
	}
	close(release)
	nr.native.Close()
	if nr.sessions("fresh-drop") != 0 {
		t.Fatal("the tracked owner finishes after the caller is gone")
	}
}

func TestFreshDroppedCallerDoesNotCancelPostcommitOwner(t *testing.T) {
	t.Parallel()
	droppedCallerFinishes(t, "api_fresh_after_commit")
}

func TestFreshDroppedCallerAfterCommitPollOwnerFinishes(t *testing.T) {
	t.Parallel()
	droppedCallerFinishes(t, "api_fresh_commit_polled")
}

func TestFreshRealCommitSyntheticLostAckReadsExactAbsence(t *testing.T) {
	t.Parallel()
	nr := newNativeRig(t)
	session := db.NewULID()
	nr.renameSession(session)
	nr.exec("INSERT INTO api_bot_attempts(id,session_id,bot_id,generation,ordinal,request_hash,requested_speed,state,reserved_microusd,pricing_version,created_at) VALUES('fresh-lost-hold',?,'r2-bot',1,0,'fixture','standard','reserved',123,'fixture',?)", session, db.Now())
	nr.lostAck.Store(session, true)
	target := FreshTarget{SessionID: session, Generation: 1}
	if err := nr.native.ExplicitRetire(context.Background(), "r2-bot", target); err != nil {
		t.Fatal("the readback proves exact absence", err)
	}
	if nr.sessions(session) != 0 || nr.count("SELECT count(*) FROM api_bot_join_receipts WHERE session_id=?", session) != 0 ||
		nr.count("SELECT count(*) FROM api_bot_attempts WHERE id='fresh-lost-hold' AND state='unknown' AND reserved_microusd=123") != 1 ||
		nr.count("SELECT count(*) FROM messages WHERE id='r2-message' AND content='fixture'") != 1 {
		t.Fatal("committed state")
	}
	if err := nr.native.ExplicitRetire(context.Background(), "r2-bot", target); !errors.Is(err, RetireUnconfirmed) {
		t.Fatal(err)
	}
}

func TestFreshSameTargetCanRetryAfterDefiniteRollback(t *testing.T) {
	t.Parallel()
	nr := newNativeRig(t)
	nr.ddl("CREATE TRIGGER fresh_reject_delete BEFORE DELETE ON api_bot_sessions BEGIN SELECT RAISE(ABORT,'fixture'); END")
	if err := nr.native.ExplicitRetire(context.Background(), "r2-bot", r2Target); !errors.Is(err, RetireStorage) {
		t.Fatal(err)
	}
	if nr.sessions("r2-session") != 1 || nr.rt.ExplicitRetireQuarantined("r2-bot") {
		t.Fatal("a definite rollback keeps the session and clears the quarantine")
	}
	nr.ddl("DROP TRIGGER fresh_reject_delete")
	if err := nr.native.ExplicitRetire(context.Background(), "r2-bot", r2Target); err != nil {
		t.Fatal(err)
	}
}

func TestExplicitRetireThatCannotBeginItsTransactionIsStorageAndLeavesNoQuarantine(t *testing.T) {
	t.Parallel()
	nr := newNativeRig(t)
	err := nr.native.ExplicitRetire(db.WithWriteTxBudget(context.Background(), time.Nanosecond), "r2-bot", r2Target)
	if !errors.Is(err, RetireStorage) {
		t.Fatalf("a transaction that never began must be storage, got %v", err)
	}
	if nr.rt.ExplicitRetireQuarantined("r2-bot") {
		t.Fatal("nothing was written, the quarantine must be cleared")
	}
	if nr.sessions("r2-session") != 1 {
		t.Fatal("the session must be kept")
	}
	if err := nr.native.ExplicitRetire(context.Background(), "r2-bot", r2Target); err != nil {
		t.Fatalf("the retry must succeed: %v", err)
	}
	if nr.sessions("r2-session") != 0 {
		t.Fatal("the retry must retire the session")
	}
}

func TestExplicitRetireBlockedBySQLiteBusyDoesNotQuarantineLaterStarts(t *testing.T) {
	t.Parallel()
	nr := newNativeRig(t)
	ctx := context.Background()
	holder, err := nr.raw.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer holder.Close()
	if _, err := holder.ExecContext(ctx, "BEGIN IMMEDIATE"); err != nil {
		t.Fatal(err)
	}
	err = nr.native.ExplicitRetire(db.WithWriteTxBudget(ctx, 300*time.Millisecond), "r2-bot", r2Target)
	if _, rerr := holder.ExecContext(ctx, "ROLLBACK"); rerr != nil {
		t.Fatal(rerr)
	}
	if !errors.Is(err, RetireStorage) {
		t.Fatalf("a busy database at BEGIN must be storage, got %v", err)
	}
	if nr.rt.ExplicitRetireQuarantined("r2-bot") || nr.sessions("r2-session") != 1 {
		t.Fatal("nothing was written: no quarantine, session kept")
	}
	res, err := nr.native.Start(ctx, "r2-bot", StartMode{Fresh: &r2Target})
	if err != nil || res.RunID == "" {
		t.Fatalf("a start after the busy retire must not be refused as retire_quarantined: %+v %v", res, err)
	}
}

func TestFreshReceiptEvidenceBoundIsEnforcedForExactTarget(t *testing.T) {
	t.Parallel()
	for _, history := range []int64{4095, 4096} {
		t.Run(fmt.Sprint(history), func(t *testing.T) {
			t.Parallel()
			nr := newNativeRig(t)
			now := db.Now()
			nr.raw.Exec("WITH RECURSIVE n(x) AS (VALUES(0) UNION ALL SELECT x+1 FROM n WHERE x+1<?) INSERT INTO turns(id,conversation_id,run_id,origin,status,delivery,created_at) SELECT printf('h%04d',x),'r2-conv','r2-run','web','completed','ok',? FROM n", history, now)
			nr.raw.Exec("INSERT INTO api_bot_join_receipts(session_id,bot_id,run_id,turn_id,generation,revision,outcome,final_text,state,created_at,processed_at) SELECT 'r2-session','r2-bot','r2-run',t.id,1,CAST(substr(t.id,2) AS INTEGER),'completed','fixture','applied',?,? FROM turns t WHERE t.id LIKE 'h%'", now, now)
			nr.raw.Exec("INSERT INTO messages(id,conversation_id,turn_id,role,content,source,created_at) SELECT 'm-'||t.id,'r2-conv',t.id,'assistant','fixture','transcript',? FROM turns t WHERE t.id LIKE 'h%'", now)
			if nr.count("SELECT count(*) FROM messages WHERE id LIKE 'm-h%'") != history {
				t.Fatal("fixture")
			}
			err := nr.native.ExplicitRetire(db.WithWriteTxBudget(context.Background(), time.Minute), "r2-bot", r2Target)
			if history == 4095 && err != nil || history == 4096 && !errors.Is(err, RetireUnresolved) {
				t.Fatal(history, err)
			}
			want := int64(0)
			if history == 4096 {
				want = 1
			}
			if nr.sessions("r2-session") != want {
				t.Fatal(history)
			}
		})
	}
}

func TestExplicitRetireStopsTheOwnerRunAndRefusesAnotherActiveRun(t *testing.T) {
	t.Parallel()
	nr := newNativeRig(t)
	nr.exec("UPDATE runs SET state='running' WHERE id='r2-run'")
	nr.exec("INSERT INTO runs(id,bot_id,state,started_at) VALUES('other-run','r2-bot','exited',?)", db.Now())
	nr.exec("UPDATE runs SET state='exited' WHERE id='r2-run'")
	nr.exec("UPDATE runs SET state='running' WHERE id='other-run'")
	if err := nr.native.ExplicitRetire(context.Background(), "r2-bot", r2Target); !errors.Is(err, RetireBusy) || nr.stopper.calls.Load() != 0 {
		t.Fatal("an active run that is not the owner keeps the session", err)
	}
	nr.exec("UPDATE runs SET state='exited' WHERE id='other-run'")
	nr.exec("UPDATE runs SET state='running' WHERE id='r2-run'")
	if err := nr.native.ExplicitRetire(context.Background(), "r2-bot", r2Target); err != nil || nr.stopper.calls.Load() != 1 || nr.sessions("r2-session") != 0 {
		t.Fatal("the owner run is stopped first, then the session is retired", err)
	}
	for _, bad := range []FreshTarget{{SessionID: "", Generation: 1}, {SessionID: "x", Generation: 0}} {
		if err := nr.native.ExplicitRetire(context.Background(), "r2-bot", bad); !errors.Is(err, RetireIdentityMismatch) {
			t.Fatal(bad, err)
		}
	}
	var z *Native
	if err := z.ExplicitRetire(context.Background(), "r2-bot", r2Target); !errors.Is(err, RetireUnconfirmed) {
		t.Fatal(err)
	}
	if _, err := NewNative(NativeDeps{}); !errors.Is(err, ErrNativeNotReady) {
		t.Fatal(err)
	}
}

func startReason(err error) string {
	var se StartError
	switch {
	case err == nil:
		return "OK"
	case !errors.As(err, &se):
		return "OTHER"
	case se.Kind == StartRefused:
		return se.Reason
	case se.Kind == StartUnconfirmed:
		return "UNCONFIRMED"
	}
	return "OTHER"
}

func (nr *nativeRig) apiBot(id string) {
	nr.exec("INSERT INTO bots(id,project_id,name,kind,effort,fast,hook_token,created_at) VALUES(?,'p',?,'claude-api','high',0,'fixture',?)", id, id, db.Now())
}

func TestNativeStartRefusesWithASpecificReasonBeforeAnySideEffect(t *testing.T) {
	t.Parallel()
	nr := newNativeRig(t)
	nr.apiBot("refuse-api")
	resume := StartMode{}
	start := func() string {
		_, err := nr.native.Start(context.Background(), "refuse-api", resume)
		return startReason(err)
	}
	for _, reason := range []string{"api_bot_disabled", "api_bot_turn_cost_cap_missing"} {
		nr.pre.reason = reason
		if got := start(); got != reason {
			t.Fatal(got)
		}
	}
	nr.pre.reason = ""
	nr.pre.limits.MaxTurnCostMicrousd = 1000
	if got := start(); got != "api_bot_turn_cost_cap_too_low" {
		t.Fatal(got)
	}
	nr.pre.limits.MaxTurnCostMicrousd = 5_000_000
	nr.pre.sandbox = false
	if got := start(); got != "api_bot_sandbox_unavailable" {
		t.Fatal(got)
	}
	nr.pre.sandbox = true
	nr.pre.key = "api_bot_key_unavailable"
	if got := start(); got != "api_bot_key_unavailable" {
		t.Fatal(got)
	}
	nr.exec("UPDATE projects SET host='remote-x' WHERE id='p'")
	nr.pre.sandbox = false
	if got := start(); got != "api_bot_host_offline" {
		t.Fatal(got)
	}
	nr.pre.connected = true
	if got := start(); got != "api_bot_key_unavailable" {
		t.Fatal("a remote project skips the local sandbox", got)
	}
	nr.rt.SetDependenciesInstalled(true)
	nr.pre.limits.MaxTurnCostMicrousd = 1
	if got := start(); got != "OK" {
		t.Fatal("installed dependencies skip the reserve, sandbox and key checks", got)
	}
	if nr.count("SELECT COUNT(*) FROM runs WHERE bot_id='refuse-api'") != 1 {
		t.Fatal("拒絕不留 run")
	}
}

func TestAnAlreadyRunningAPIBotAnswersActiveRunForPlainResumeOnly(t *testing.T) {
	t.Parallel()
	nr := newNativeRig(t)
	nr.apiBot("already")
	nr.exec("INSERT INTO runs(id,bot_id,state,agent_status,started_at,host) VALUES('run-already','already','running','idle',?,'local')", db.Now())
	_, err := nr.native.Start(context.Background(), "already", StartMode{})
	var se StartError
	if !errors.As(err, &se) || se.Kind != StartActiveRun || se.RunID != "run-already" {
		t.Fatal("一般續接要回 ActiveRun", err)
	}
	for _, mode := range []StartMode{{Required: true}, {Fresh: &FreshTarget{SessionID: "s-none", Generation: 1}}} {
		_, err := nr.native.Start(context.Background(), "already", mode)
		if errors.As(err, &se) && se.Kind == StartActiveRun {
			t.Fatal("required resume 與 Fresh 不能合併", mode)
		}
	}
	if nr.count("SELECT COUNT(*) FROM runs WHERE bot_id='already' AND state IN ('starting','running')") != 1 {
		t.Fatal("沒有另開第二個 run")
	}
}

func TestNativePreflightRefusalStopsAFreshStartBeforeStopOrDelete(t *testing.T) {
	t.Parallel()
	nr := newNativeRig(t)
	nr.exec("UPDATE runs SET state='running' WHERE id='r2-run'")
	nr.exec("UPDATE api_bot_sessions SET expires_at=?", db.IsoIn(3600))
	nr.pre.reason = "api_bot_disabled"
	if _, err := nr.native.Start(context.Background(), "r2-bot", StartMode{Fresh: &r2Target}); err == nil {
		t.Fatal("refused")
	}
	if nr.count("SELECT count(*) FROM runs WHERE id='r2-run' AND state='running'") != 1 || nr.sessions("r2-session") != 1 || nr.stopper.calls.Load() != 0 ||
		nr.count("SELECT count(*) FROM api_bot_attempts") != 0 {
		t.Fatal("a refused preflight neither stops the run nor deletes the session")
	}
}

func TestNativeFreshStartRetiresThenCreatesARunUnderOneBotLock(t *testing.T) {
	t.Parallel()
	nr := newNativeRig(t)
	nr.exec("UPDATE runs SET state='running' WHERE id='r2-run'")
	committed, finish := make(chan struct{}), make(chan struct{})
	nr.races.Store("api_fresh_after_commit|r2-session", func() { close(committed); <-finish })
	first := make(chan startOut, 1)
	go func() {
		res, err := nr.native.Start(context.Background(), "r2-bot", StartMode{Fresh: &r2Target})
		first <- startOut{res, err}
	}()
	select {
	case <-committed:
	case <-time.After(10 * time.Second):
		t.Fatal("fresh postcommit barrier")
	}
	queued := make(chan struct{})
	nr.pending.Store("r2-bot", queued)
	second := make(chan error, 1)
	go func() {
		_, err := nr.native.Start(context.Background(), "r2-bot", StartMode{Fresh: &r2Target})
		second <- err
	}()
	select {
	case <-queued:
	case <-time.After(10 * time.Second):
		t.Fatal("the second start must wait on the bot lock")
	}
	close(finish)
	out := <-first
	if out.err != nil || out.res.RunID == "" || out.res.Resumed {
		t.Fatal(out)
	}
	if err := <-second; err == nil {
		t.Fatal("the old target is gone once the first start holds the lock through its new run")
	}
	if nr.count("SELECT count(*) FROM runs WHERE bot_id='r2-bot' AND state='running'") != 1 || nr.sessions("r2-session") != 0 {
		t.Fatal("one new run, the retired session is gone")
	}
}

func TestNativeStartResumesOnlyWithADurableProof(t *testing.T) {
	t.Parallel()
	nr := newNativeRig(t)
	nr.exec("UPDATE api_bot_sessions SET expires_at=?, checkpoint_json=?", db.IsoIn(3600), settledCheckpoint)
	res, err := nr.native.Start(context.Background(), "r2-bot", StartMode{Required: true})
	if err != nil || !res.Resumed {
		t.Fatal("a settled session resumes", err)
	}
	nr.exec("UPDATE runs SET state='exited' WHERE id=?", res.RunID)
	nr.exec("UPDATE api_bot_join_receipts SET state='pending', processed_at=NULL")
	_, err = nr.native.Start(context.Background(), "r2-bot", StartMode{})
	if got := startReason(err); got != "api_receipt_unsettled" {
		t.Fatal(got)
	}
	nr.exec("DELETE FROM api_bot_join_receipts")
	nr.exec("DELETE FROM api_bot_sessions")
	if _, err := nr.native.Start(context.Background(), "r2-bot", StartMode{Required: true}); startReason(err) != "UNCONFIRMED" {
		t.Fatal("a required resume without a session is unconfirmed", err)
	}
	res, err = nr.native.Start(context.Background(), "r2-bot", StartMode{})
	if err != nil || res.Resumed {
		t.Fatal("a plain start without a session starts fresh", err)
	}
	nr.exec("UPDATE runs SET state='exited' WHERE id=?", res.RunID)
	nr.rt.mu.Lock()
	nr.rt.quarantine["r2-bot"] = &tag{}
	nr.rt.mu.Unlock()
	if _, err := nr.native.Start(context.Background(), "r2-bot", StartMode{}); startReason(err) != "UNCONFIRMED" {
		t.Fatal("a quarantined bot does not start", err)
	}
}

func TestNativeStartFailsClosedWhenTheGateIsClosedOrShuttingDown(t *testing.T) {
	t.Parallel()
	nr := newNativeRig(t)
	nr.rt.gate.state.Store(gatePending)
	if _, err := nr.native.Start(context.Background(), "r2-bot", StartMode{}); startReason(err) != "UNCONFIRMED" {
		t.Fatal(err)
	}
	if err := nr.native.ExplicitRetire(context.Background(), "r2-bot", r2Target); !errors.Is(err, RetireBusy) {
		t.Fatal(err)
	}
	var z *Native
	if _, err := z.Start(context.Background(), "r2-bot", StartMode{}); startReason(err) != "UNCONFIRMED" {
		t.Fatal(err)
	}
	if nr.pre.calls != 0 || nr.count("SELECT count(*) FROM runs WHERE bot_id='r2-bot' AND state='running'") != 0 {
		t.Fatal("no side effect")
	}
}
