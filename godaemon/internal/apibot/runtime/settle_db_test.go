package runtime

import (
	"context"
	"database/sql"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/apibot/core"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/apibot/runner"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/testdb"
)

const (
	blockReply   = "CREATE TRIGGER completion_fault BEFORE INSERT ON messages WHEN NEW.role='assistant' BEGIN SELECT RAISE(ABORT,'synthetic completion fault'); END"
	unblockReply = "DROP TRIGGER completion_fault"
)

type faultStore struct {
	DBCompletionStore
	stores     int
	loseBefore bool
	loseAfter  func()
}

func (s *faultStore) Store(ctx context.Context, key runner.TurnKey, id core.AdapterIdentity, p core.Payload) (runner.Outcome, error) {
	s.stores++
	if s.stores == 1 && s.loseBefore {
		return runner.Outcome{}, runner.ErrAmbiguous
	}
	out, err := s.DBCompletionStore.Store(ctx, key, id, p)
	if s.stores == 1 && s.loseAfter != nil && err == nil && out.Committed != nil {
		s.loseAfter()
		return runner.Outcome{}, runner.ErrAmbiguous
	}
	return out, err
}

type dbSettle struct {
	*rig
	raw    *sql.DB
	id     core.AdapterIdentity
	store  *faultStore
	owner  *CompletionOwner
	commit *SessionCommit
}

func newDBSettle(t *testing.T) *dbSettle {
	t.Helper()
	store0, path := testdb.ShadowStore(t, seed)
	raw, err := sql.Open("sqlite", "file:"+path+"?_pragma=busy_timeout(10000)")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { raw.Close() })
	g := newRig(t, func(c *Config) { c.Store = store0 })
	g.store = store0
	id := core.AdapterIdentity{SessionID: "s", BotID: "b", RunID: "r", TurnID: "t", Generation: 1}
	fence := db.Fence{Session: "s", Bot: "b", Run: "r", Turn: "t", Generation: 1}
	checkpoint := func(pending bool) db.Checkpoint {
		cp, err := db.NewCheckpoint(map[string]any{"messages": []any{map[string]any{"role": "user", "content": "fixture"}}, "responses": []any{}, "api_pending": pending, "tool_pending": nil, "completed_tool_ids": []any{}})
		if err != nil {
			t.Fatal(err)
		}
		return cp
	}
	if err := db.APIBotCreate(context.Background(), g.store, fence, checkpoint(false)); err != nil {
		t.Fatal(err)
	}
	attempt := db.Attempt{ID: "completion-reservation", RequestHash: "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef", Speed: "standard", ReservedMicrousd: 250, PricingVersion: "fixture-v1"}
	if _, err := db.APIBotReserve(context.Background(), g.store, fence, attempt, checkpoint(true), 1000, 10); err != nil {
		t.Fatal(err)
	}
	store := &faultStore{DBCompletionStore: DBCompletionStore{DB: g.store}}
	owner := &CompletionOwner{Store: store, Key: runner.TurnKey{BotID: "b", RunID: "r", TurnID: "t"}, Identity: id,
		Hooks: SettleHooks{Delay: func(int) time.Duration { return time.Millisecond }}}
	return &dbSettle{rig: g, raw: raw, id: id, store: store, owner: owner, commit: &SessionCommit{Runtime: g.rt, BotID: "b", Identity: id}}
}

func (d *dbSettle) ddl(query string) {
	d.t.Helper()
	if _, err := d.raw.Exec(query); err != nil {
		d.t.Error(err)
	}
}

func (d *dbSettle) onFailure(n int, fn func()) {
	d.owner.Hooks.RetryObserved = func(failures int) {
		if failures == n {
			fn()
		}
		if failures > n+20 {
			d.shutdown()
		}
	}
}

func (d *dbSettle) settle() *Settled {
	return d.rt.Settle(context.Background(), d.owner, CompletionCompleted, text("answer"), d.commit)
}

func (d *dbSettle) row() string {
	return d.scalar("SELECT r.state||' '||t.status||' '||a.state||' '||a.reserved_microusd||' '||(SELECT count(*) FROM messages m WHERE m.turn_id=t.id AND m.role='assistant') FROM runs r JOIN turns t ON t.run_id=r.id JOIN api_bot_attempts a ON a.turn_id=t.id")
}

func (d *dbSettle) receiptState() string {
	return d.scalar("SELECT state FROM api_bot_join_receipts WHERE turn_id='t'")
}

func (d *dbSettle) stopRun() {
	d.exec("UPDATE runs SET state='stopped'")
	d.exec("UPDATE turns SET status='failed'")
	d.exec("UPDATE api_bot_attempts SET state='unknown'")
}

func (d *dbSettle) mustHaveSettled(got *Settled) {
	d.t.Helper()
	if got == nil || !got.Published {
		d.t.Fatalf("%+v row=%q", got, d.row())
	}
	if d.scalar("SELECT status FROM turns") != "completed" || d.scalar("SELECT count(*) FROM messages WHERE role='assistant'") != "1" || d.receiptState() != "applied" {
		d.t.Fatalf("row=%q receipt=%q", d.row(), d.receiptState())
	}
	if cur, ok := d.rt.SessionCursorOf("b"); !ok || cur.Identity != d.id {
		d.t.Fatalf("%+v %v", cur, ok)
	}
}

func TestSettleDBRecoversFromARolledBackCommit(t *testing.T) {
	t.Parallel()
	for name, at := range map[string]int{"first retry": 1, "after the short retries": CompletionMaxAttempts} {
		t.Run(name, func(t *testing.T) {
			d := newDBSettle(t)
			d.ddl(blockReply)
			d.onFailure(at, func() { d.ddl(unblockReply) })
			d.mustHaveSettled(d.settle())
		})
	}
}

func TestSettleDBBackoffKeepsTheReceiptAndAStopWins(t *testing.T) {
	t.Parallel()
	d := newDBSettle(t)
	d.ddl(blockReply)
	d.onFailure(CompletionMaxAttempts, func() {
		if got := d.row(); got != "running in_flight reserved 250 0" || d.receiptState() != "pending" {
			t.Errorf("before stop: %q %q", got, d.receiptState())
		}
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		release, err := d.rt.bothGates(ctx, RunKey{"b", "r"})
		if err != nil {
			t.Errorf("backoff must release every gate: %v", err)
			return
		}
		d.stopRun()
		release()
	})
	if got := d.settle(); got != nil {
		t.Fatalf("%+v", got)
	}
	d.ddl(unblockReply)
	if got := d.row(); got != "stopped failed unknown 250 0" || d.receiptState() != "fenced" {
		t.Fatalf("%q %q", got, d.receiptState())
	}
}

func TestSettleDBStoppedOwnerWithAPrunedSessionExitsWithoutRecreatingState(t *testing.T) {
	t.Parallel()
	d := newDBSettle(t)
	d.ddl(blockReply)
	d.onFailure(CompletionMaxAttempts, func() {
		d.stopRun()
		d.exec("DELETE FROM api_bot_sessions")
	})
	if got := d.settle(); got != nil {
		t.Fatalf("%+v", got)
	}
	if d.scalar("SELECT count(*) FROM api_bot_sessions") != "0" || d.scalar("SELECT count(*) FROM api_bot_join_receipts") != "0" || d.scalar("SELECT count(*) FROM messages WHERE role='assistant'") != "0" {
		t.Fatal("a pruned session must stay gone")
	}
}

func TestSettleDBShutdownKeepsThePendingReceipt(t *testing.T) {
	t.Parallel()
	d := newDBSettle(t)
	d.ddl(blockReply)
	d.onFailure(CompletionMaxAttempts, d.shutdown)
	if got := d.settle(); got != nil {
		t.Fatalf("%+v", got)
	}
	if got := d.row(); got != "running in_flight reserved 250 0" || d.receiptState() != "pending" {
		t.Fatalf("%q %q", got, d.receiptState())
	}
	if _, ok := d.rt.SessionCursorOf("b"); ok {
		t.Fatal("no cursor without a commit")
	}
}

func TestSettleDBAmbiguousBeforeAnyWriteRetriesTheWriterOnce(t *testing.T) {
	t.Parallel()
	d := newDBSettle(t)
	d.store.loseBefore = true
	d.mustHaveSettled(d.settle())
	if d.store.stores != 2 {
		t.Fatalf("stores=%d", d.store.stores)
	}
}

func TestSettleDBUnreadableProofNeverCallsTheWriterAgain(t *testing.T) {
	t.Parallel()
	d := newDBSettle(t)
	d.store.loseBefore = true
	d.ddl("ALTER TABLE api_bot_join_receipts RENAME TO hidden_join_receipts")
	d.onFailure(CompletionMaxAttempts, func() {
		if d.store.stores != 1 {
			t.Errorf("stores=%d", d.store.stores)
		}
		d.ddl("ALTER TABLE hidden_join_receipts RENAME TO api_bot_join_receipts")
	})
	d.mustHaveSettled(d.settle())
	if d.store.stores != 2 {
		t.Fatalf("stores=%d", d.store.stores)
	}
}

func TestSettleDBLostCommitAckRecoversReadOnly(t *testing.T) {
	t.Parallel()
	d := newDBSettle(t)
	d.store.loseAfter = func() { d.ddl("ALTER TABLE api_bot_join_receipts RENAME TO hidden_join_receipts") }
	reached := false
	d.onFailure(CompletionMaxAttempts, func() {
		reached = true
		d.ddl("ALTER TABLE hidden_join_receipts RENAME TO api_bot_join_receipts")
	})
	d.mustHaveSettled(d.settle())
	if !reached || d.store.stores != 1 {
		t.Fatalf("a completed turn alone must not end recovery: reached=%v stores=%d", reached, d.store.stores)
	}
}
