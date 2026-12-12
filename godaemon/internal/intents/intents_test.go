package intents

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"strings"
	"sync"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/appstate"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/testdb"
)

type fix struct {
	t    *testing.T
	ctx  context.Context
	s    *Store
	path string
}

func newFix(t *testing.T) *fix {
	core, path := testdb.ShadowStore(t, "")
	return &fix{t: t, ctx: context.Background(), s: &Store{Core: core, Inbox: SupervisorInbox{}}, path: path}
}

type inserted struct {
	Intent
	New bool
}

func (f *fix) insert(kind, subject, host string, payload any, ttl int64) inserted {
	f.t.Helper()
	var id string
	err := f.s.Core.Write(f.ctx, func(q db.CoreConn) error {
		var err error
		id, err = InsertPendingOn(f.ctx, q, kind, subject, host, payload, ttl)
		return err
	})
	if err != nil {
		if !strings.Contains(err.Error(), "UNIQUE") {
			f.t.Fatal(err)
		}
		var open []Intent
		if err := f.s.Core.Read(func(q db.CoreConn) error {
			var err error
			open, err = queryIntents(f.ctx, q, sqlOpenFor, kind, subject)
			return err
		}); err != nil || len(open) != 1 {
			f.t.Fatalf("open row vanished: %v", err)
		}
		return inserted{Intent: open[0]}
	}
	return inserted{Intent: f.get(id), New: true}
}

func (f *fix) get(id string) Intent {
	f.t.Helper()
	i, err := f.s.Get(f.ctx, id)
	if err != nil || i == nil {
		f.t.Fatalf("get %s: %v", id, err)
	}
	return *i
}

func (f *fix) claim(id, boot string) bool {
	f.t.Helper()
	ok, err := f.s.Claim(f.ctx, id, boot)
	if err != nil {
		f.t.Fatal(err)
	}
	return ok
}

func (f *fix) exec(stmt string, args ...any) {
	f.t.Helper()
	if _, err := f.s.exec(f.ctx, stmt, args...); err != nil {
		f.t.Fatal(err)
	}
}

func (f *fix) expire(boot string, hosts []string) []string {
	f.t.Helper()
	out, err := f.s.ExpireOverdue(f.ctx, db.Now(), boot, hosts)
	if err != nil {
		f.t.Fatal(err)
	}
	ids := []string{}
	for _, i := range out {
		ids = append(ids, i.ID)
	}
	return ids
}

func TestOneOpenIntentPerTargetAndKindAndARetryIsTheSameOne(t *testing.T) {
	f := newFix(t)
	a := f.insert("restart", "bot-1", "local", map[string]any{"resume": true}, 900)
	if !a.New {
		t.Fatal("first is new")
	}
	again := f.insert("restart", "bot-1", "local", map[string]any{}, 900)
	if again.New || again.ID != a.ID {
		t.Fatal("second is the same")
	}
	if !f.insert("delete_bot", "bot-1", "local", map[string]any{}, 900).New || !f.insert("restart", "bot-2", "local", map[string]any{}, 900).New {
		t.Fatal("other kind/target must not conflict")
	}
	if p, _ := a.Payload().(map[string]any); p["resume"] != true {
		t.Fatal(a.Payload())
	}
	if ok, err := f.s.Complete(f.ctx, a.ID); !ok || err != nil {
		t.Fatal(err)
	}
	if !f.insert("restart", "bot-1", "local", map[string]any{}, 900).New {
		t.Fatal("after done a new one opens")
	}
}

func TestClaimIsACASThatOnlyTakesOverADeadBootsIntent(t *testing.T) {
	f := newFix(t)
	a := f.insert("promote", "bot-1", "local", map[string]any{}, 900)
	if !f.claim(a.ID, "boot-A") || f.claim(a.ID, "boot-A") || !f.claim(a.ID, "boot-B") {
		t.Fatal("cas")
	}
	if f.get(a.ID).Attempts != 2 {
		t.Fatal(f.get(a.ID).Attempts)
	}
}

func TestDaemonBootClaimsPriorIntentsOnce(t *testing.T) {
	boot := appstate.Daemon().BootID()
	for _, previous := range []struct {
		name string
		boot string
	}{
		{"generated", appstate.New("").BootID()},
		{"legacy", "daemon"},
	} {
		for _, kind := range []string{"delete_bot", "delete_project", "restart", "promote"} {
			t.Run(previous.name+"/"+kind, func(t *testing.T) {
				f := newFix(t)
				a := f.insert(kind, "fixture-target", "local", nil, 900)
				if !f.claim(a.ID, previous.boot) || !f.claim(a.ID, boot) {
					t.Fatal("a prior boot's intent must be claimed by the current boot")
				}
				if f.claim(a.ID, appstate.Daemon().BootID()) {
					t.Fatal("the current boot must not claim its own running intent")
				}
				if got := f.get(a.ID); got.OwnerBoot == nil || *got.OwnerBoot != boot || got.Attempts != 2 {
					t.Fatalf("claim must set the current owner and count exactly one takeover: %+v", got)
				}
			})
		}
	}
}

func TestClaimRacesHaveExactlyOneWinner(t *testing.T) {
	f := newFix(t)
	a := f.insert("promote", "bot-race", "local", map[string]any{}, 900)
	var wg sync.WaitGroup
	var mu sync.Mutex
	wins := 0
	for range 16 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			ok, err := f.s.Claim(f.ctx, a.ID, "boot-same")
			if err != nil {
				t.Error(err)
			}
			if ok {
				mu.Lock()
				wins++
				mu.Unlock()
			}
		}()
	}
	wg.Wait()
	if wins != 1 || f.get(a.ID).Attempts != 1 {
		t.Fatalf("wins=%d attempts=%d", wins, f.get(a.ID).Attempts)
	}
}

func TestAFailingIntentIsRetriedAFewTimesThenGivenUp(t *testing.T) {
	f := newFix(t)
	a := f.insert("delete_bot", "bot-1", "local", map[string]any{}, 900)
	for n := int64(1); n <= MaxAttempts; n++ {
		if !f.claim(a.ID, "boot-"+string(rune('0'+n))) {
			t.Fatalf("claim %d", n)
		}
		gaveUp, err := f.s.RecordFailure(f.ctx, a.ID, "disk full")
		if err != nil || gaveUp != (n == MaxAttempts) {
			t.Fatalf("attempt %d: %v %v", n, gaveUp, err)
		}
	}
	d := f.get(a.ID)
	if d.Status != "failed" || d.LastError == nil || *d.LastError != "disk full" || f.claim(a.ID, "boot-x") {
		t.Fatal(d)
	}
}

func TestPromoteRecoveryChargesFailuresAndNotifiesAtomically(t *testing.T) {
	f := newFix(t)
	a := f.insert("promote", "bot-promote", "local", map[string]any{}, 3600)
	if !f.claim(a.ID, "old-boot") {
		t.Fatal("original claim failed")
	}
	claim := func() {
		t.Helper()
		ok, err := f.s.ClaimPromoteRecovery(f.ctx, a.ID, "boot")
		if err != nil || !ok {
			t.Fatalf("promote claim: %v %v", ok, err)
		}
	}
	for want := int64(1); want < MaxAttempts; want++ {
		claim()
		claim()
		i := f.get(a.ID)
		if i.Attempts != want || i.Status != "running" || i.OwnerBoot == nil || *i.OwnerBoot != "boot" {
			t.Fatal(i)
		}
		if gaveUp, err := f.s.RecordPromoteRecoveryFailure(f.ctx, a.ID, "old-boot", "stale worker"); err != nil || gaveUp || f.get(a.ID).Attempts != want {
			t.Fatalf("stale worker charged a failure: %v %v", gaveUp, err)
		}
		if want == MaxAttempts-1 {
			f.s.Inbox = failingInbox{}
			if gaveUp, err := f.s.RecordPromoteRecoveryFailure(f.ctx, a.ID, "boot", "disk full"); err == nil || gaveUp {
				t.Fatalf("inbox failure did not abort: %v %v", gaveUp, err)
			}
			if got := f.get(a.ID); got.Status != "running" || got.Attempts != want {
				t.Fatalf("inbox failure left a partial update: %v", got)
			}
			f.s.Inbox = SupervisorInbox{}
		}
		gaveUp, err := f.s.RecordPromoteRecoveryFailure(f.ctx, a.ID, "boot", "disk full")
		if err != nil || gaveUp != (want+1 == MaxAttempts) || f.get(a.ID).Attempts != want+1 {
			t.Fatalf("failure %d: %v %v", want+1, gaveUp, err)
		}
	}
	i := f.get(a.ID)
	if i.Status != "failed" || i.LastError == nil || *i.LastError != "disk full" {
		t.Fatal(i)
	}
	if ok, err := f.s.ClaimPromoteRecovery(f.ctx, a.ID, "boot"); err != nil || ok {
		t.Fatalf("terminal promote claimed: %v %v", ok, err)
	}
	if gaveUp, err := f.s.RecordPromoteRecoveryFailure(f.ctx, a.ID, "boot", "again"); err != nil || gaveUp {
		t.Fatalf("terminal promote failed again: %v %v", gaveUp, err)
	}
	var notices int
	if err := f.s.Core.Read(func(q db.CoreConn) error {
		return scalar(f.ctx, q, &notices, "SELECT COUNT(*) FROM supervisor_inbox WHERE kind = 'intent_failed'")
	}); err != nil || notices != 1 {
		t.Fatalf("notices=%d err=%v", notices, err)
	}
}

func TestOverdueOpenIntentsFailAndFinishedOnesAreSweptLater(t *testing.T) {
	f := newFix(t)
	late := f.insert("restart", "bot-1", "local", map[string]any{}, -5)
	fine := f.insert("restart", "bot-2", "local", map[string]any{}, 900)
	f.claim(late.ID, "boot-A")
	f.claim(fine.ID, "boot-A")
	if got := f.expire("boot-A", []string{"local"}); len(got) != 1 || got[0] != late.ID {
		t.Fatal(got)
	}
	if f.get(late.ID).Status != "failed" || f.get(fine.ID).Status != "running" {
		t.Fatal("status")
	}
	if n, err := f.s.SweepFinished(f.ctx); n != 0 || err != nil {
		t.Fatal(n, err)
	}
	f.exec("UPDATE intents SET updated_at = '2020-01-01T00:00:00.000Z' WHERE id = ?", late.ID)
	if n, err := f.s.SweepFinished(f.ctx); n != 1 || err != nil {
		t.Fatal(n, err)
	}
}

func TestAnIntentLeftByADeadBootIsNotExpiredBeforeThisBootTriedIt(t *testing.T) {
	f := newFix(t)
	i := f.insert("delete_bot", "bot-1", "local", map[string]any{}, -3600)
	f.claim(i.ID, "boot-dead")
	if got := f.expire("boot-new", []string{"local"}); len(got) != 0 {
		t.Fatal(got)
	}
	if f.get(i.ID).Status != "running" {
		t.Fatal("still open")
	}
	open, _ := f.s.Open(f.ctx)
	if len(open) != 1 || open[0].ID != i.ID {
		t.Fatal(open)
	}
	f.claim(i.ID, "boot-new")
	if got := f.expire("boot-new", []string{"local"}); len(got) != 1 || got[0] != i.ID || f.get(i.ID).Status != "failed" {
		t.Fatal(got)
	}
}

func TestAnIntentNobodyWillEverClaimStillConvergesToFailedAndNotifies(t *testing.T) {
	f := newFix(t)
	gone := f.insert("delete_bot", "bot-1", "rusty-box", map[string]any{}, -5)
	f.claim(gone.ID, "boot-dead")
	still := f.insert("delete_bot", "bot-2", "local", map[string]any{}, -5)
	f.claim(still.ID, "boot-dead")
	if got := f.expire("boot-new", nil); len(got) != 0 {
		t.Fatal(got)
	}
	if got := f.expire("boot-new", []string{"local"}); len(got) != 1 || got[0] != gone.ID {
		t.Fatal(got)
	}
	if e := f.get(gone.ID).LastError; e == nil || !strings.Contains(*e, "no longer configured") {
		t.Fatal(e)
	}
	if f.get(still.ID).Status != "running" {
		t.Fatal("still configured")
	}
	f.exec("UPDATE intents SET created_at = ? WHERE id = ?", db.IsoIn(-HardTTLSecs-60), still.ID)
	if got := f.expire("boot-new", []string{"local"}); len(got) != 1 || got[0] != still.ID || f.get(still.ID).Status != "failed" {
		t.Fatal(got)
	}
	var n int64
	if err := f.s.Core.Read(func(q db.CoreConn) error {
		return scalar(f.ctx, q, &n, "SELECT COUNT(*) FROM supervisor_inbox WHERE kind = 'intent_failed'")
	}); err != nil || n != 2 {
		t.Fatal(n, err)
	}
}

func TestAWriterLandingBetweenTheReadAndTheWriteDoesNotRefuseTheRestart(t *testing.T) {
	f := newFix(t)
	subject := "bot-814-" + db.NewULID()
	other, err := sql.Open("sqlite", "file:"+f.path+"?_pragma=busy_timeout(0)")
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close()
	var wrote *bool
	f.s.afterRestartRead = func(s string) {
		if s != subject {
			return
		}
		_, err := InsertPendingOn(f.ctx, other, "restart", "another-bot", "local", map[string]any{}, 900)
		ok := err == nil
		wrote = &ok
	}
	id, err := f.s.PrepareRestart(f.ctx, subject, "local", map[string]any{}, 900, "boot-A")
	if err != nil {
		t.Fatalf("a concurrent writer must not refuse the restart: %v", err)
	}
	if wrote == nil || *wrote {
		t.Fatal("the restart holds the write lock from its read on; the other writer waits")
	}
	if f.get(id).Status != "pending" {
		t.Fatal("pending")
	}
}

func TestPrepareRestartRefreshesOwnRunningAndSupersedesDormant(t *testing.T) {
	f := newFix(t)
	a, err := f.s.PrepareRestart(f.ctx, "bot-r", "local", map[string]any{"v": 1}, 900, "boot-A")
	if err != nil {
		t.Fatal(err)
	}
	f.claim(a, "boot-A")
	b, err := f.s.PrepareRestart(f.ctx, "bot-r", "remote", map[string]any{"v": 2}, 900, "boot-A")
	if err != nil || b != a || f.get(a).Host != "remote" || f.get(a).Status != "running" {
		t.Fatal("own running refreshed in place", err)
	}
	c, err := f.s.PrepareRestart(f.ctx, "bot-r", "local", map[string]any{}, 900, "boot-B")
	if err != nil || c == a {
		t.Fatal("dormant superseded", err)
	}
	old := f.get(a)
	if old.Status != "abandoned" || old.LastError == nil || *old.LastError != "superseded by a new explicit restart" || f.get(c).Status != "pending" {
		t.Fatal(old)
	}
}

func TestInsertClaimedTakesOverOrCreatesRunning(t *testing.T) {
	f := newFix(t)
	id, ok, err := f.s.InsertClaimed(f.ctx, "delete_bot", "bot-c", "local", map[string]any{}, 900, "boot-A")
	if err != nil || !ok {
		t.Fatal(err)
	}
	i := f.get(id)
	if i.Status != "running" || i.Attempts != 1 || *i.OwnerBoot != "boot-A" {
		t.Fatal(i)
	}
	if id2, ok, _ := f.s.InsertClaimed(f.ctx, "delete_bot", "bot-c", "local", map[string]any{}, 900, "boot-A"); id2 != id || ok {
		t.Fatal("held by self")
	}
	if id3, ok, _ := f.s.InsertClaimed(f.ctx, "delete_bot", "bot-c", "local", map[string]any{}, 900, "boot-B"); id3 != id || !ok || f.get(id).Attempts != 2 {
		t.Fatal("take over dead boot")
	}
}

func TestFinishTransitionsAndOwnedRequeue(t *testing.T) {
	f := newFix(t)
	a := f.insert("promote", "bot-f", "local", map[string]any{}, 900)
	f.claim(a.ID, "boot-A")
	if ok, _ := f.s.RecordFailureOnOwned(f.ctx, a.ID, "boot-B", "x"); ok {
		t.Fatal("not owner")
	}
	if ok, _ := f.s.RecordFailureOnOwned(f.ctx, a.ID, "boot-A", "x"); !ok || f.get(a.ID).Status != "pending" {
		t.Fatal("owned requeue")
	}
	if ok, _ := f.s.Abandon(f.ctx, a.ID, "nothing happened"); !ok || f.get(a.ID).Status != "abandoned" {
		t.Fatal("abandon")
	}
	if ok, _ := f.s.Fail(f.ctx, a.ID, "late"); ok {
		t.Fatal("finished intents are terminal")
	}
	var id string
	if err := f.s.Core.Write(f.ctx, func(q db.CoreConn) error {
		var err error
		id, err = RecordDone(f.ctx, q, "retire_child", "bot-k", "local", map[string]any{"cause": "agent_missing"})
		return err
	}); err != nil || f.get(id).Status != "done" {
		t.Fatal(err)
	}
	recent, err := f.s.Recent(f.ctx, 1)
	if err != nil || len(recent) != 1 {
		t.Fatal(err)
	}
}

func TestFailClosedWithoutStoreOrInbox(t *testing.T) {
	var s *Store
	if _, err := s.Claim(context.Background(), "x", "b"); !errors.Is(err, ErrStoreMissing) {
		t.Fatal(err)
	}
	f := newFix(t)
	a := f.insert("promote", "bot-n", "local", map[string]any{}, 900)
	f.s.Inbox = nil
	if ok, err := f.s.FailAndNotify(f.ctx, a.ID, "x"); ok || !errors.Is(err, ErrInboxMissing) || f.get(a.ID).Status != "pending" {
		t.Fatal("must not fail silently", err)
	}
	f.s.Inbox = failingInbox{}
	if ok, err := f.s.FailAndNotify(f.ctx, a.ID, "x"); ok || err == nil || f.get(a.ID).Status != "pending" {
		t.Fatal("mark and notify must commit together", err)
	}
}

type failingInbox struct{}

func (failingInbox) PushFailed(context.Context, db.CoreConn, Intent, string) error {
	return errors.New("inbox down")
}

func TestSQLIsVerbatim(t *testing.T) {
	b, err := os.ReadFile("../../../daemon/src/intents.rs")
	if err != nil {
		t.Fatal(err)
	}
	src := string(b)
	for name, s := range map[string]string{"sqlGet": sqlGet, "sqlOpenRestart": sqlOpenRestart, "sqlRefreshRestart": sqlRefreshRestart, "sqlSupersede": sqlSupersede,
		"sqlInsertPending": sqlInsertPending, "sqlInsertDone": sqlInsertDone, "sqlClaim": sqlClaim, "sqlOpenID": sqlOpenID, "sqlInsertClaimed": sqlInsertClaimed,
		"sqlFinish": sqlFinish, "sqlFail": sqlFail, "sqlAttempts": sqlAttempts, "sqlRequeue": sqlRequeue, "sqlRequeueOwned": sqlRequeueOwned, "sqlOpen": sqlOpen,
		"sqlSweepEndedTmpl": sqlSweepEndedTmpl, "sqlSweepFailedTmpl": sqlSweepFailedTmpl, "sqlRecent": sqlRecent, "sqlOpenFor": sqlOpenFor} {
		if !strings.Contains(src, `"`+s+`"`) {
			t.Errorf("%s drifted from intents.rs", name)
		}
	}
	for _, lit := range []string{"pub const MAX_ATTEMPTS: i64 = 5;", "pub const HARD_TTL_SECS: i64 = 7 * 24 * 3600;", "ago(24 * 3600)", "ago(30 * 24 * 3600)", `"intent_failed"`} {
		if !strings.Contains(src, lit) && !strings.Contains(read(t, "../../../daemon/src/runners/app_ports_p11.rs"), lit) {
			t.Errorf("constant %q drifted", lit)
		}
	}
	p11 := read(t, "../../../daemon/src/runners/app_ports_p11.rs")
	if !strings.Contains(p11, `"{} 沒能補完（已試 {} 次）：{err}。請人工確認 {} 的狀態。"`) || !strings.Contains(p11, `&format!("intent_failed:{}", intent.id)`) {
		t.Error("inbox payload drifted")
	}
	base := read(t, "../../../crates/am-base/src/db.rs")
	if !strings.Contains(base, `format!("COALESCE(strftime('%Y-%m-%dT%H:%M:%fZ', {col}), {col})")`) || tsSQL("x") != "COALESCE(strftime('%Y-%m-%dT%H:%M:%fZ', x), x)" {
		t.Error("ts_sql drifted")
	}
}

func read(t *testing.T, p string) string {
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestPromoteStagingCannotStealOrReversePreservation(t *testing.T) {
	f := newFix(t)
	id, err := f.s.BeginPromote(f.ctx, "kid", "local", "boot", "", map[string]any{"new_id": "bot"}, 3600)
	if err != nil {
		t.Fatal(err)
	}
	if i := f.get(id); i.Step == nil || *i.Step != "staging" {
		t.Fatal(i)
	}
	if _, err = f.s.BeginPromote(f.ctx, "kid", "local", "other", "", nil, 3600); err == nil {
		t.Fatal("overwrote open intent")
	}
	if err = f.s.SavePromote(f.ctx, id, "other", "ready", nil); err == nil {
		t.Fatal("lost ownership")
	}
	if err = f.s.SavePromote(f.ctx, id, "boot", "preserve", map[string]any{"dest": "here"}); err != nil {
		t.Fatal(err)
	}
	if err = f.s.SavePromote(f.ctx, id, "boot", "ready", nil); err == nil {
		t.Fatal("resumed promotion")
	}
	if expired, e := f.s.ExpireOverdue(f.ctx, "2099-01-01T00:00:00Z", "boot", nil); e != nil || len(expired) > 0 {
		t.Fatal(expired, e)
	}
	if i := f.get(id); i.Step == nil || *i.Step != "preserve" || i.PayloadJSON != `{"dest":"here","protection_version":1}` {
		t.Fatal(i)
	}
}

func TestExpiredPromoteWaitsForRecoveryBudget(t *testing.T) {
	f := newFix(t)
	p := f.insert("promote", "slow", "local", map[string]any{}, -3600)
	if !f.claim(p.ID, "old") {
		t.Fatal("original claim")
	}
	if got := f.expire("boot", []string{"local"}); len(got) != 0 {
		t.Fatal(got)
	}
	for attempt := int64(1); attempt < MaxAttempts; attempt++ {
		if ok, err := f.s.ClaimPromoteRecovery(f.ctx, p.ID, "boot"); !ok || err != nil {
			t.Fatal(ok, err)
		}
		expired, err := f.s.ExpireOverdue(f.ctx, db.IsoIn(10*60), "boot", []string{"local"})
		if err != nil || len(expired) != 0 {
			t.Fatalf("host reconciliation interrupted wait %d: %v %v", attempt, expired, err)
		}
		if got := f.get(p.ID); got.Status != "running" || got.Attempts != attempt {
			t.Fatal(got)
		}
		gaveUp, err := f.s.RecordPromoteRecoveryFailure(f.ctx, p.ID, "boot", "wait limit")
		if err != nil || gaveUp != (attempt+1 == MaxAttempts) {
			t.Fatal(gaveUp, err)
		}
		if got := f.expire("boot", []string{"local"}); len(got) != 0 {
			t.Fatal("expired between retries", got)
		}
		wantNotices := 0
		if gaveUp {
			wantNotices = 1
		}
		var notices int
		if err := f.s.Core.Read(func(q db.CoreConn) error {
			return scalar(f.ctx, q, &notices, "SELECT COUNT(*) FROM supervisor_inbox WHERE kind='intent_failed'")
		}); err != nil || notices != wantNotices {
			t.Fatal(attempt, notices, err)
		}
	}
}

func TestPromoteClaimInvalidatesStaleExpiryAndKeepsIdleTimeout(t *testing.T) {
	f := newFix(t)
	p := f.insert("promote", "slow", "local", nil, -5)
	f.claim(p.ID, "boot")
	snapshot := f.get(p.ID)
	if ok, err := f.s.ClaimPromoteRecovery(f.ctx, p.ID, "boot"); !ok || err != nil {
		t.Fatal(ok, err)
	}
	if failed, err := f.s.failAndNotify(f.ctx, p.ID, "expired", &snapshot); failed || err != nil {
		t.Fatal("stale expiry", failed, err)
	}
	f.exec("UPDATE intents SET created_at=? WHERE id=?", db.IsoIn(-HardTTLSecs-1), p.ID)
	if expired := f.expire("boot", []string{"local"}); len(expired) != 0 {
		t.Fatal("active wait crossed hard cutoff", expired)
	}
	f.exec("UPDATE intents SET created_at=? WHERE id=?", db.Now(), p.ID)
	if expired, err := f.s.ExpireOverdue(f.ctx, db.IsoIn(3601), "boot", []string{"local"}); err != nil || len(expired) != 1 || expired[0].ID != p.ID {
		t.Fatal("abandoned recovery never expires", expired, err)
	}
}
