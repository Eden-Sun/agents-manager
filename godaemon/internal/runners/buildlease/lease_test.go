package buildlease_test

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"regexp"
	"sync"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/runners/buildcounts"
	. "github.com/Eden-Sun/agents-manager/godaemon/internal/runners/buildlease"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/testdb"
)

var ctx = context.Background()

func newLease(t *testing.T, max int, seed string) Lease {
	t.Helper()
	t.Setenv("AM_BUILD_MAX_CONCURRENT", "")
	store, _ := testdb.ShadowStore(t, seed)
	cfg := buildcounts.DefaultBuild()
	if max > 0 {
		cfg.MaxConcurrent = max
	}
	return Lease{Store: store, Lock: &sync.Mutex{}, Config: func() buildcounts.Build { return cfg }}
}

func exec(t *testing.T, l Lease, stmt string, args ...any) {
	t.Helper()
	if err := l.Store.Write(ctx, func(q db.CoreConn) error {
		_, err := q.ExecContext(ctx, stmt, args...)
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

func holders(t *testing.T, l Lease) []string {
	t.Helper()
	var out []string
	if err := l.Store.Read(func(q db.CoreConn) error {
		rows, err := q.QueryContext(ctx, "SELECT holder FROM build_slots ORDER BY since")
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var h string
			if err := rows.Scan(&h); err != nil {
				return err
			}
			out = append(out, h)
		}
		return rows.Err()
	}); err != nil {
		t.Fatal(err)
	}
	return out
}

func scalar(t *testing.T, l Lease, stmt string, args ...any) sql.NullString {
	t.Helper()
	var v sql.NullString
	if err := l.Store.Read(func(q db.CoreConn) error {
		rows, err := q.QueryContext(ctx, stmt, args...)
		if err != nil {
			return err
		}
		defer rows.Close()
		if rows.Next() {
			return rows.Scan(&v)
		}
		return rows.Err()
	}); err != nil {
		t.Fatal(err)
	}
	return v
}

func acq(t *testing.T, l Lease, holder string, bot *string) Acquired {
	t.Helper()
	got, err := l.Acquire(ctx, holder, bot, "test", "local")
	if err != nil {
		t.Fatal(err)
	}
	return got
}

func want(t *testing.T, got Acquired, k Kind, why string) Acquired {
	t.Helper()
	if got.Kind != k {
		t.Fatalf("%s: got %+v", why, got)
	}
	return got
}

func renew(t *testing.T, l Lease, holder, token string) (string, RenewErr) {
	t.Helper()
	exp, r, err := l.Renew(ctx, holder, token)
	if err != nil {
		t.Fatal(err)
	}
	return exp, r
}

func release(t *testing.T, l Lease, holder, token string) {
	t.Helper()
	if err := l.Release(ctx, holder, token); err != nil {
		t.Fatal(err)
	}
}

func ptr(s string) *string { return &s }

func TestAReleaseThatCannotWriteSaysSo(t *testing.T) {
	l := newLease(t, 0, "CREATE TRIGGER no_release BEFORE DELETE ON build_slots BEGIN SELECT RAISE(ABORT, 'locked'); END;")
	g := want(t, acq(t, l, "A:1", nil), Granted, "first")
	if err := l.Release(ctx, "A:1", g.Token); err == nil {
		t.Fatal("a release whose DELETE fails must report the error")
	}
}

func TestABotCannotFloodTheBuildQueueWithHolders(t *testing.T) {
	l := newLease(t, 1, "")
	for i := 0; i < MaxRowsPerBot; i++ {
		if got := acq(t, l, fmt.Sprintf("flood:%d", i), ptr("BOTA")); got.Kind != Granted && got.Kind != Waiting {
			t.Fatalf("row %d: %+v", i, got)
		}
	}
	want(t, acq(t, l, "flood:extra", ptr("BOTA")), TooManyForBot, "33rd holder")
	if acq(t, l, "flood:1", ptr("BOTA")).Kind == TooManyForBot {
		t.Fatal("an existing holder re-polling is not a new row")
	}
	want(t, acq(t, l, "b:1", ptr("BOTB")), Waiting, "another bot is unaffected")
	if n := len(holders(t, l)); n != MaxRowsPerBot+1 {
		t.Fatalf("table grew to %d rows", n)
	}
	want(t, acq(t, l, "manual:1", nil), Waiting, "a manual caller has no cap")
}

func TestOnlyTheConfiguredNumberOfConcurrentAcquiresAreGranted(t *testing.T) {
	l := newLease(t, 2, "")
	results := make([]Acquired, 5)
	var wg sync.WaitGroup
	for i := range results {
		wg.Add(1)
		go func() {
			defer wg.Done()
			got, err := l.Acquire(ctx, fmt.Sprintf("agent-%d:%d", i, i), nil, "test", "local")
			if err != nil {
				t.Error(err)
			}
			results[i] = got
		}()
	}
	wg.Wait()
	granted, waiting := 0, 0
	for _, r := range results {
		switch r.Kind {
		case Granted:
			granted++
		case Waiting:
			waiting++
		case HolderOwnedByAnotherBot, TooManyForBot:
			t.Fatal(r)
		}
	}
	if granted != 2 || waiting != 3 {
		t.Fatalf("granted %d waiting %d: %+v", granted, waiting, results)
	}
	if n := len(holders(t, l)); n != 5 {
		t.Fatalf("waiters must be visible too: %d rows", n)
	}
}

func TestReleasingASlotFreesCapacityForAWaiter(t *testing.T) {
	l := newLease(t, 1, "")
	g := want(t, acq(t, l, "first", nil), Granted, "first")
	want(t, acq(t, l, "second", nil), Waiting, "full")
	release(t, l, "first", g.Token)
	want(t, acq(t, l, "second", nil), Granted, "released, the next one gets it")
}

func TestAHolderThatStopsRenewingLosesItsSlotAfterTTL(t *testing.T) {
	l := newLease(t, 1, "")
	acq(t, l, "dead", nil)
	exec(t, l, "UPDATE build_slots SET expires_at = '2020-01-01T00:00:00.000Z' WHERE holder = 'dead'")
	want(t, acq(t, l, "new-holder", nil), Granted, "an expired slot is reclaimed")
}

func TestReAcquiringAnAlreadyHeldSlotIsIdempotent(t *testing.T) {
	l := newLease(t, 1, "")
	a := want(t, acq(t, l, "me", nil), Granted, "first")
	b := want(t, acq(t, l, "me", nil), Granted, "held must not become waiting")
	if a.Token != b.Token || a.ExpiresAt != b.ExpiresAt {
		t.Fatal(a, b)
	}
}

func TestBuildSlotTokensAreIndependent128BitBearerSecrets(t *testing.T) {
	l := newLease(t, 0, "")
	g := want(t, acq(t, l, "secret-check", nil), Granted, "first")
	if !regexp.MustCompile(`^[0-9a-f]{32}$`).MatchString(g.Token) {
		t.Fatalf("slot token must be 32 lower-case hex chars: %q", g.Token)
	}
	if a, b := NewToken(), NewToken(); a == b {
		t.Fatal("tokens must be random")
	}
}

func TestRenewChecksTheTokenAndRefusesASlotNobodyHolds(t *testing.T) {
	l := newLease(t, 1, "")
	g := want(t, acq(t, l, "me", nil), Granted, "first")
	if _, r := renew(t, l, "me", "wrong-token"); r != TokenMismatch {
		t.Fatal(r)
	}
	if _, r := renew(t, l, "nobody", "anything"); r != NotFound {
		t.Fatal(r)
	}
	exp, r := renew(t, l, "me", g.Token)
	if r != Renewed {
		t.Fatal(r)
	}
	if got := scalar(t, l, "SELECT expires_at FROM build_slots WHERE holder = 'me'"); got.String != exp {
		t.Fatalf("stored %q, reported %q", got.String, exp)
	}
	exec(t, l, "UPDATE build_slots SET expires_at = '0001-01-01T00:00:00.000Z' WHERE holder = 'me'")
	if _, r := renew(t, l, "me", g.Token); r != NotFound {
		t.Fatal("an expired slot must be re-acquired", r)
	}
}

func TestRenewExtendsByTheConfiguredTTLAndTouchesLastSeen(t *testing.T) {
	base := time.Date(2026, 12, 11, 8, 0, 0, 0, time.UTC)
	now := base
	defer db.SetNowFunc(func() time.Time { return now })()
	l := newLease(t, 1, "")
	g := want(t, acq(t, l, "me", nil), Granted, "first")
	if g.ExpiresAt != "2026-12-11T08:03:00.000Z" {
		t.Fatal(g.ExpiresAt)
	}
	now = base.Add(time.Minute)
	exp, r := renew(t, l, "me", g.Token)
	if r != Renewed || exp != "2026-12-11T08:04:00.000Z" {
		t.Fatal(exp, r)
	}
	if got := scalar(t, l, "SELECT last_seen FROM build_slots WHERE holder = 'me'"); got.String != "2026-12-11T08:01:00.000Z" {
		t.Fatal(got)
	}
}

func TestRenewDoesNotReportSuccessWhenItsUpdateChangesNoRow(t *testing.T) {
	l := newLease(t, 1, `CREATE TRIGGER remove_slot_during_renew BEFORE UPDATE OF expires_at ON build_slots
             BEGIN DELETE FROM build_slots WHERE holder = OLD.holder; SELECT RAISE(IGNORE); END;`)
	g := want(t, acq(t, l, "A", nil), Granted, "first")
	if _, r := renew(t, l, "A", g.Token); r != NotFound {
		t.Fatal("zero rows updated must not be renewed:true", r)
	}
	if n := len(holders(t, l)); n != 0 {
		t.Fatal("the race removed the old slot", n)
	}
	want(t, acq(t, l, "B", nil), Granted, "B gets the real free slot")
}

func TestAForgedTokenCannotReleaseAnotherHoldersSlot(t *testing.T) {
	l := newLease(t, 0, "")
	g := want(t, acq(t, l, "victim", ptr("BOTA")), Granted, "first")
	release(t, l, "victim", "guessed-token")
	if _, r := renew(t, l, "victim", g.Token); r != Renewed {
		t.Fatal("the valid lease must remain held")
	}
}

func TestAWaiterThatGivesUpReleasesItsPlaceAtOnce(t *testing.T) {
	l := newLease(t, 1, "")
	g := want(t, acq(t, l, "A:1", nil), Granted, "first")
	want(t, acq(t, l, "B:2", nil), Waiting, "full")
	want(t, acq(t, l, "C:3", nil), Waiting, "full")
	release(t, l, "A:1", g.Token)
	want(t, acq(t, l, "C:3", nil), Waiting, "B is still ahead")
	if err := l.ReleaseAs(ctx, "B:2", "", nil); err != nil {
		t.Fatal(err)
	}
	want(t, acq(t, l, "C:3", nil), Granted, "B gave up, C goes")
}

func TestReleaseWithAnEmptyTokenDoesNotTouchAHeldSlot(t *testing.T) {
	l := newLease(t, 1, "")
	g := want(t, acq(t, l, "A:1", ptr("BOTA")), Granted, "first")
	for _, bot := range []*string{ptr("BOTA"), nil} {
		if err := l.ReleaseAs(ctx, "A:1", "", bot); err != nil {
			t.Fatal(err)
		}
	}
	if _, r := renew(t, l, "A:1", g.Token); r != Renewed {
		t.Fatal("held row and token survive")
	}
}

func TestAWaitingRowOfAnotherBotIsNotCancelled(t *testing.T) {
	l := newLease(t, 1, "")
	acq(t, l, "H:1", nil)
	want(t, acq(t, l, "W:2", ptr("BOTA")), Waiting, "full")
	has := func() bool {
		for _, h := range holders(t, l) {
			if h == "W:2" {
				return true
			}
		}
		return false
	}
	_ = l.ReleaseAs(ctx, "W:2", "", ptr("BOTB"))
	if !has() {
		t.Fatal("BOTB cancelled BOTA's place")
	}
	_ = l.ReleaseAs(ctx, "W:2", "", ptr("BOTA"))
	if has() {
		t.Fatal("own place must be cancellable")
	}
}

func TestAcquireReapsDeadHeldAndStaleWaitingButLeavesLiveWaiters(t *testing.T) {
	l := newLease(t, 1, "")
	acq(t, l, "holder", nil)
	want(t, acq(t, l, "dead-waiter", nil), Waiting, "full")
	want(t, acq(t, l, "live-waiter", nil), Waiting, "full")
	exec(t, l, "UPDATE build_slots SET expires_at = '2020-01-01T00:00:00.000Z' WHERE holder = 'holder'")
	exec(t, l, "UPDATE build_slots SET last_seen = '2020-01-01T00:00:00.000Z' WHERE holder = 'dead-waiter'")
	want(t, acq(t, l, "live-waiter", nil), Granted, "the live waiter is next")
	if hs := holders(t, l); len(hs) != 1 || hs[0] != "live-waiter" {
		t.Fatal(hs)
	}
}

func TestWaitersAreGrantedInTheOrderTheyFirstQueuedNotTheOrderTheyPollIn(t *testing.T) {
	l := newLease(t, 1, "")
	first := want(t, acq(t, l, "first", nil), Granted, "first")
	want(t, acq(t, l, "a", nil), Waiting, "a")
	time.Sleep(5 * time.Millisecond)
	want(t, acq(t, l, "b", nil), Waiting, "b")
	time.Sleep(5 * time.Millisecond)
	want(t, acq(t, l, "c", nil), Waiting, "c")
	release(t, l, "first", first.Token)
	want(t, acq(t, l, "c", nil), Waiting, "c is last")
	want(t, acq(t, l, "b", nil), Waiting, "a is ahead of b")
	a := want(t, acq(t, l, "a", nil), Granted, "a queued first")
	release(t, l, "a", a.Token)
	want(t, acq(t, l, "c", nil), Waiting, "c still last")
	want(t, acq(t, l, "b", nil), Granted, "b's turn")
}

func TestADeadWaiterAtTheFrontOfTheQueueDoesNotBlockTheOnesBehindIt(t *testing.T) {
	l := newLease(t, 1, "")
	g := want(t, acq(t, l, "first", nil), Granted, "first")
	want(t, acq(t, l, "dead-front", nil), Waiting, "full")
	time.Sleep(5 * time.Millisecond)
	want(t, acq(t, l, "alive-second", nil), Waiting, "full")
	exec(t, l, "UPDATE build_slots SET last_seen = '2020-01-01T00:00:00.000Z' WHERE holder = 'dead-front'")
	release(t, l, "first", g.Token)
	want(t, acq(t, l, "alive-second", nil), Granted, "a dead ticket must not block")
	for _, h := range holders(t, l) {
		if h == "dead-front" {
			t.Fatal("dead ticket still there")
		}
	}
}

func TestAWaiterThatStoppedPollingDoesNotHoldTheFrontOfTheQueueForAMinute(t *testing.T) {
	l := newLease(t, 1, "")
	g := want(t, acq(t, l, "first", nil), Granted, "first")
	slow := want(t, acq(t, l, "aaa-slow-front", nil), Waiting, "full")
	want(t, acq(t, l, "zzz-behind", nil), Waiting, "full")
	exec(t, l, "UPDATE build_slots SET last_seen = ? WHERE holder = 'aaa-slow-front'", db.IsoIn(-30))
	release(t, l, "first", g.Token)
	behind := want(t, acq(t, l, "zzz-behind", nil), Granted, "a silent front ticket must not block")
	found := false
	for _, h := range holders(t, l) {
		found = found || h == "aaa-slow-front"
	}
	if !found {
		t.Fatal("the slow waiter's row must stay")
	}
	again := want(t, acq(t, l, "aaa-slow-front", nil), Waiting, "zzz-behind holds the slot")
	if again.Since != slow.Since {
		t.Fatal("re-polling must keep the original place", again.Since, slow.Since)
	}
	release(t, l, "zzz-behind", behind.Token)
	want(t, acq(t, l, "aaa-slow-front", nil), Granted, "its turn as soon as the slot frees")
}

func TestAWaiterThatPolledRecentlyStillHoldsTheFrontOfTheQueue(t *testing.T) {
	l := newLease(t, 1, "")
	g := want(t, acq(t, l, "first", nil), Granted, "first")
	want(t, acq(t, l, "aaa-live-front", nil), Waiting, "full")
	want(t, acq(t, l, "zzz-behind", nil), Waiting, "full")
	exec(t, l, "UPDATE build_slots SET last_seen = ? WHERE holder = 'aaa-live-front'", db.IsoIn(-10))
	release(t, l, "first", g.Token)
	want(t, acq(t, l, "zzz-behind", nil), Waiting, "a live waiter cannot be jumped")
	want(t, acq(t, l, "aaa-live-front", nil), Granted, "front of the queue")
}

func TestABotCannotReuseAnotherBotsHolderOrQueuePosition(t *testing.T) {
	l := newLease(t, 1, "")
	owner := want(t, acq(t, l, "shared-holder", ptr("OWNER")), Granted, "owner")
	want(t, acq(t, l, "shared-holder", ptr("ATTACKER")), HolderOwnedByAnotherBot, "take owner lease")
	again := want(t, acq(t, l, "shared-holder", ptr("OWNER")), Granted, "owner again")
	if again.Token != owner.Token {
		t.Fatal("owner's token changed")
	}
	release(t, l, "shared-holder", owner.Token)
	acq(t, l, "blocker", nil)
	want(t, acq(t, l, "queued-holder", ptr("OWNER")), Waiting, "owner's second holder waits")
	want(t, acq(t, l, "queued-holder", ptr("ATTACKER")), HolderOwnedByAnotherBot, "take queue position")
	if got := scalar(t, l, "SELECT bot_id FROM build_slots WHERE holder = 'queued-holder'"); got.String != "OWNER" {
		t.Fatal(got)
	}
	want(t, acq(t, l, "manual-row", nil), Waiting, "manual")
	want(t, acq(t, l, "manual-row", ptr("OWNER")), HolderOwnedByAnotherBot, "a bot cannot take a manual row")
}

func TestAWaitingRowKeepsItsPlaceAndRecordsLastSeen(t *testing.T) {
	base := time.Date(2026, 12, 11, 8, 0, 0, 0, time.UTC)
	now := base
	defer db.SetNowFunc(func() time.Time { return now })()
	l := newLease(t, 1, "")
	acq(t, l, "h", nil)
	w := want(t, acq(t, l, "w", nil), Waiting, "full")
	if w.Active != 1 || w.Since != "2026-12-11T08:00:00.000Z" {
		t.Fatal(w)
	}
	now = base.Add(10 * time.Second)
	w2 := want(t, acq(t, l, "w", nil), Waiting, "full")
	if w2.Since != w.Since {
		t.Fatal(w2)
	}
	if got := scalar(t, l, "SELECT last_seen FROM build_slots WHERE holder = 'w'"); got.String != "2026-12-11T08:00:10.000Z" {
		t.Fatal(got)
	}
	if got := scalar(t, l, "SELECT token FROM build_slots WHERE holder = 'w'"); !got.Valid || got.String != "" {
		t.Fatal("a waiting row has an empty token", got)
	}
}

func TestEveryEntryPointHoldsTheSlotLock(t *testing.T) {
	l := newLease(t, 1, "")
	lock := &sync.Mutex{}
	l.Lock = lock
	g := want(t, acq(t, l, "h", nil), Granted, "first")
	calls := map[string]func(){
		"acquire": func() { _, _ = l.Acquire(ctx, "x", nil, "", "local") },
		"renew":   func() { _, _, _ = l.Renew(ctx, "h", g.Token) },
		"release": func() { _ = l.ReleaseAs(ctx, "x", "", nil) },
	}
	for name, call := range calls {
		lock.Lock()
		done := make(chan struct{})
		go func() { call(); close(done) }()
		select {
		case <-done:
			t.Fatalf("%s ran without the build-slot lock", name)
		case <-time.After(50 * time.Millisecond):
		}
		lock.Unlock()
		<-done
	}
}

func TestSQLIsVerbatim(t *testing.T) {
	for got, want := range map[string]string{
		SQLReapExpiredHeld:  "DELETE FROM build_slots WHERE status = 'held' AND expires_at <= ?",
		SQLReapStaleWaiting: "DELETE FROM build_slots WHERE status = 'waiting' AND last_seen <= ?",
		SQLAhead:            "SELECT since, holder FROM build_slots WHERE status = 'waiting' AND holder != ? AND last_seen > ? ORDER BY since, holder LIMIT 1",
		SQLRenew:            "UPDATE build_slots SET expires_at = ?, last_seen = ? WHERE holder = ? AND token = ? AND status = 'held' AND expires_at = ?",
	} {
		if got != want {
			t.Errorf("%q != %q", got, want)
		}
	}
	if StaleWaiting != 60*time.Second || FIFOLiveWaiter != 20*time.Second || MaxRowsPerBot != 32 || MaxFieldChars != 200 {
		t.Fatal("constants drifted from Rust")
	}
}

func TestEachEntryPointKeepsTheLockForItsWholeCriticalSection(t *testing.T) {
	l := newLease(t, 1, "")
	lock := &sync.Mutex{}
	l.Lock = lock
	g := want(t, acq(t, l, "h", nil), Granted, "first")
	ops := map[string]func(){
		"acquire": func() { _, _ = l.Acquire(ctx, "x", nil, "", "local") },
		"renew":   func() { _, _, _ = l.Renew(ctx, "h", g.Token) },
		"release": func() { _ = l.ReleaseAs(ctx, "x", "", nil) },
	}
	for name, op := range ops {
		inside, resume := make(chan struct{}), make(chan struct{})
		restore := SetCriticalHook(func(got string) {
			if got == name {
				close(inside)
				<-resume
			}
		})
		done := make(chan struct{})
		go func() { op(); close(done) }()
		select {
		case <-inside:
		case <-done:
			restore()
			t.Fatalf("%s never reached its critical section", name)
		}
		if lock.TryLock() {
			lock.Unlock()
			t.Errorf("%s let go of the build-slot lock inside its critical section", name)
		}
		close(resume)
		<-done
		restore()
	}
}

func TestHoldersQueuedInTheSameMillisecondGoInHolderOrder(t *testing.T) {
	l := newLease(t, 1, "")
	g := want(t, acq(t, l, "first", nil), Granted, "first")
	want(t, acq(t, l, "zzz", nil), Waiting, "full")
	want(t, acq(t, l, "aaa", nil), Waiting, "full")
	exec(t, l, "UPDATE build_slots SET since = '2026-12-11T08:00:00.000Z' WHERE status = 'waiting'")
	release(t, l, "first", g.Token)
	want(t, acq(t, l, "zzz", nil), Waiting, "aaa sorts first at the same since")
	want(t, acq(t, l, "aaa", nil), Granted, "aaa's turn")
}

func TestAFailedGrantKeepsTheReapsAlreadyDone(t *testing.T) {
	l := newLease(t, 1, "CREATE TRIGGER block_new BEFORE INSERT ON build_slots WHEN NEW.holder = 'new' BEGIN SELECT RAISE(ABORT, 'blocked'); END;")
	acq(t, l, "dead-held", nil)
	want(t, acq(t, l, "dead-waiter", nil), Waiting, "full")
	exec(t, l, "UPDATE build_slots SET expires_at = '2020-01-01T00:00:00.000Z', last_seen = '2020-01-01T00:00:00.000Z'")
	if _, err := l.Acquire(ctx, "new", nil, "test", "local"); err == nil {
		t.Fatal("the grant must fail")
	}
	if hs := holders(t, l); len(hs) != 0 {
		t.Fatal("reaps are committed before the grant, like Rust:", hs)
	}
}

func TestAFailedSecondReapLeavesTheFirstReapCommitted(t *testing.T) {
	l := newLease(t, 1, "CREATE TRIGGER block_wait_reap BEFORE DELETE ON build_slots WHEN OLD.status = 'waiting' BEGIN SELECT RAISE(ABORT, 'blocked'); END;")
	acq(t, l, "dead-held", nil)
	want(t, acq(t, l, "dead-waiter", nil), Waiting, "full")
	exec(t, l, "UPDATE build_slots SET expires_at = '2020-01-01T00:00:00.000Z', last_seen = '2020-01-01T00:00:00.000Z'")
	if _, err := l.Acquire(ctx, "new", nil, "test", "local"); err == nil {
		t.Fatal("the waiting reap must fail")
	}
	if hs := holders(t, l); len(hs) != 1 || hs[0] != "dead-waiter" {
		t.Fatal("each reap commits on its own, like Rust:", hs)
	}
}

func TestRenewUsesConstantTimeTokenComparison(t *testing.T) {
	source, err := os.ReadFile("lease.go")
	if err != nil {
		t.Fatal(err)
	}
	if !regexp.MustCompile(`subtle\.ConstantTimeCompare\(\[\]byte\(row\.token\), \[\]byte\(token\)\)`).Match(source) {
		t.Fatal("renew must use constant-time comparison")
	}
}
