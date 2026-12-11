package livedebt

import (
	"context"
	"database/sql"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	apibotcore "github.com/Eden-Sun/agents-manager/godaemon/internal/apibot/core"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports/portstest"
)

const (
	failStore  = "CREATE TRIGGER fail_store BEFORE INSERT ON live_apply_debts BEGIN SELECT RAISE(ABORT,'store down'); END;"
	failCommit = "CREATE TRIGGER fail_commit BEFORE UPDATE OF runtime_model ON runs BEGIN SELECT RAISE(ABORT,'commit down'); END;"
	failStamp  = "CREATE TRIGGER fail_stamp BEFORE UPDATE OF launch_rev ON runs BEGIN SELECT RAISE(ABORT,'stamp down'); END;"
	failDelete = "CREATE TRIGGER fail_delete BEFORE DELETE ON live_apply_debts BEGIN SELECT RAISE(ABORT,'delete down'); END;"
)

type sleeps struct {
	ports.Clock
	mu    sync.Mutex
	got   []time.Duration
	limit int
	gate  chan struct{}
}

func (s *sleeps) Sleep(ctx context.Context, d time.Duration) error {
	if s.gate != nil {
		select {
		case <-s.gate:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.got) >= s.limit {
		return context.Canceled
	}
	s.got = append(s.got, d)
	return nil
}

func (s *sleeps) taken() []time.Duration {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]time.Duration(nil), s.got...)
}

type countingTasks struct {
	ports.BgTasks
	n atomic.Int32
}

func (c *countingTasks) Go(ctx context.Context, name string, fn func(context.Context)) {
	c.n.Add(1)
	c.BgTasks.Go(ctx, name, fn)
}

func (e *env) raw(t *testing.T, q string) {
	t.Helper()
	conn, err := sql.Open("sqlite", "file:"+e.path)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if _, err := conn.ExecContext(testCtx, q); err != nil {
		t.Fatal(err)
	}
}

func (e *env) withClock(t *testing.T, clock ports.Clock) *countingTasks {
	t.Helper()
	tasks := &countingTasks{BgTasks: e.tasks}
	s, err := New(Deps{Store: e.store, Clock: clock, Tasks: tasks, Status: e.status, Fast: true})
	if err != nil {
		t.Fatal(err)
	}
	e.s = s
	return tasks
}

func TestNewRefusesEachMissingDep(t *testing.T) {
	t.Parallel()
	e := newEnv(t, "")
	full := Deps{Store: e.store, Clock: apibotcore.NewLiveClock(), Tasks: e.tasks, Status: e.status}
	for name, cut := range map[string]func(*Deps){
		"store":            func(d *Deps) { d.Store = nil },
		"clock":            func(d *Deps) { d.Clock = nil },
		"tasks":            func(d *Deps) { d.Tasks = nil },
		"status":           func(d *Deps) { d.Status = nil },
		"typed nil store":  func(d *Deps) { d.Store = (*db.CoreStore)(nil) },
		"typed nil status": func(d *Deps) { d.Status = (*status)(nil) },
		"typed nil tasks":  func(d *Deps) { d.Tasks = (*portstest.FakeBgTasks)(nil) },
	} {
		d := full
		cut(&d)
		if _, err := New(d); err != ErrMissingDeps {
			t.Fatalf("missing %s must be refused, got %v", name, err)
		}
	}
}

func TestAFailedStoreKeepsTheDebtInMemoryAndReportsFailure(t *testing.T) {
	t.Parallel()
	e := newEnv(t, failStore)
	e.withClock(t, &sleeps{Clock: apibotcore.NewLiveClock(), limit: 0})
	reason, ok := e.s.PersistAndCommit(testCtx, debt("r", "base", "next"))
	if ok || !strings.HasPrefix(reason, "live_runtime_debt_store_failed: ") {
		t.Fatalf("ok=%v reason=%q", ok, reason)
	}
	e.tasks.Wait()
	if !e.s.Pending("r") {
		t.Fatal("the unstored debt must stay pending in memory")
	}
	if done, err := e.s.Retry(testCtx, "r"); done || err == nil {
		t.Fatalf("a retry whose store still fails must report it: done=%v err=%v", done, err)
	}
	if !e.s.Pending("r") {
		t.Fatal("a failed re-store must keep the memory debt")
	}
	e.raw(t, "DROP TRIGGER fail_store")
	if done, err := e.s.Retry(testCtx, "r"); !done || err != nil {
		t.Fatalf("done=%v err=%v", done, err)
	}
	if e.s.Pending("r") {
		t.Fatal("a stored and committed debt is no longer pending")
	}
}

func TestASuccessfulCommitSchedulesNoRetry(t *testing.T) {
	t.Parallel()
	e := newEnv(t, "")
	tasks := e.withClock(t, &sleeps{Clock: apibotcore.NewLiveClock(), limit: 0})
	if _, ok := e.s.PersistAndCommit(testCtx, debt("r", "base", "next")); !ok {
		t.Fatal("commit must succeed")
	}
	if n := tasks.n.Load(); n != 0 || e.s.Pending("r") {
		t.Fatalf("a clean commit must not schedule a retry: tasks=%d pending=%v", n, e.s.Pending("r"))
	}
}

func TestAFailedStampStillCommitsAndRetriesTheStamp(t *testing.T) {
	t.Parallel()
	e := newEnv(t, failStamp)
	tasks := e.withClock(t, &sleeps{Clock: apibotcore.NewLiveClock(), limit: 0})
	if reason, ok := e.s.PersistAndCommit(testCtx, debt("r", "base", "next")); !ok || reason != "" {
		t.Fatalf("the runtime write succeeded, only the stamp failed: ok=%v reason=%q", ok, reason)
	}
	if tasks.n.Load() != 1 {
		t.Fatalf("the failed stamp must be retried, tasks=%d", tasks.n.Load())
	}
	e.tasks.Wait()
	if got := e.text(t, runState); got != "claude-opus-5-5|base|next" {
		t.Fatalf("the snapshot is written and live_rev waits for the stamp: %s", got)
	}
	if done, err := e.s.Retry(testCtx, "r"); done || err == nil {
		t.Fatalf("a stamp that still fails must be an error: done=%v err=%v", done, err)
	}
}

func TestACommitFailureLeavesTheDebtAndReportsIt(t *testing.T) {
	t.Parallel()
	for name, trigger := range map[string]string{"update": failCommit, "delete": failDelete} {
		e := newEnv(t, trigger)
		if err := e.s.store(testCtx, debt("r", "base", "next")); err != nil {
			t.Fatal(err)
		}
		done, err := e.s.Retry(testCtx, "r")
		if done || err == nil {
			t.Fatalf("%s: done=%v err=%v", name, done, err)
		}
		if got := e.text(t, runState); got != "-|base|-" {
			t.Fatalf("%s: a failed commit must roll back the run: %s", name, got)
		}
		if got := e.text(t, "SELECT COUNT(*) FROM live_apply_debts"); got != "1" {
			t.Fatalf("%s: the debt must stay for the next retry: %s", name, got)
		}
		if e.status.count() != 0 {
			t.Fatalf("%s: nothing changed, nothing is emitted", name)
		}
	}
}

func TestAnUnreadableDebtIsAnError(t *testing.T) {
	t.Parallel()
	e := newEnv(t, "INSERT INTO live_apply_debts (run_id, bot_id, baseline_rev, target_rev, runtime_fast, created_at) VALUES ('r','b','base','next','not-a-number','t');")
	if done, err := e.s.Retry(testCtx, "r"); done || err == nil {
		t.Fatalf("done=%v err=%v", done, err)
	}
	if got := e.text(t, runState); got != "-|base|-" {
		t.Fatal(got)
	}
	e2 := newEnv(t, "")
	e2.raw(t, "DROP TABLE live_apply_debts")
	if done, err := e2.s.Retry(testCtx, "r"); done || err == nil {
		t.Fatalf("a failed debt read must be an error: done=%v err=%v", done, err)
	}
}

func TestACommittedDebtCountsEvenWhenTheRevisionMoved(t *testing.T) {
	t.Parallel()
	e := newEnv(t, "UPDATE runs SET launch_rev='someone-else' WHERE id='r';")
	if err := e.s.store(testCtx, debt("r", "base", "next")); err != nil {
		t.Fatal(err)
	}
	done, err := e.s.Retry(testCtx, "r")
	if !done || err != nil || e.status.count() != 1 {
		t.Fatalf("a committed snapshot is done and emitted even with nothing to stamp: done=%v err=%v emits=%d", done, err, e.status.count())
	}
}

func TestAStampFailureWithoutADebtIsAnError(t *testing.T) {
	t.Parallel()
	e := newEnv(t, "UPDATE runs SET live_rev='fresh' WHERE id='r';"+failStamp)
	if done, err := e.s.Retry(testCtx, "r"); done || err == nil {
		t.Fatalf("done=%v err=%v", done, err)
	}
	if e.status.count() != 0 {
		t.Fatal("nothing was stamped")
	}
}

func TestPendingCoversAHeldDebtWithoutAWorker(t *testing.T) {
	t.Parallel()
	e := newEnv(t, "")
	e.s.memory["r"] = debt("r", "base", "next")
	if !e.s.Pending("r") {
		t.Fatal("a debt held in memory is pending")
	}
	delete(e.s.memory, "r")
	e.s.workers["r"] = struct{}{}
	if !e.s.Pending("r") {
		t.Fatal("a running retry is pending")
	}
}

func backoff(t *testing.T, fast bool, n int) []time.Duration {
	t.Helper()
	e := newEnv(t, failCommit)
	if err := e.s.store(testCtx, debt("r", "base", "next")); err != nil {
		t.Fatal(err)
	}
	clock := &sleeps{Clock: apibotcore.NewLiveClock(), limit: n}
	tasks := &countingTasks{BgTasks: e.tasks}
	s, err := New(Deps{Store: e.store, Clock: clock, Tasks: tasks, Status: e.status, Fast: fast})
	if err != nil {
		t.Fatal(err)
	}
	s.scheduleRetry(testCtx, "r")
	e.tasks.Wait()
	return clock.taken()
}

func TestRetriesBackOffFromTheFastFirstDelay(t *testing.T) {
	t.Parallel()
	ms := time.Millisecond
	got := backoff(t, true, 4)
	if want := []time.Duration{10 * ms, 20 * ms, 40 * ms, 80 * ms}; !slices.Equal(got, want) {
		t.Fatalf("sleeps %v, want %v", got, want)
	}
}

func TestRetriesStartAtAQuarterSecondAndCapAtThirtySeconds(t *testing.T) {
	t.Parallel()
	got := backoff(t, false, 10)
	want := []time.Duration{250 * time.Millisecond, 500 * time.Millisecond, time.Second, 2 * time.Second, 4 * time.Second,
		8 * time.Second, 16 * time.Second, 30 * time.Second, 30 * time.Second, 30 * time.Second}
	if !slices.Equal(got, want) {
		t.Fatalf("sleeps %v, want %v", got, want)
	}
}

func TestOnlyOneRetryWorkerRunsPerRun(t *testing.T) {
	t.Parallel()
	e := newEnv(t, "")
	clock := &sleeps{Clock: apibotcore.NewLiveClock(), limit: 0, gate: make(chan struct{})}
	tasks := e.withClock(t, clock)
	e.s.scheduleRetry(testCtx, "r")
	e.s.scheduleRetry(testCtx, "r")
	if n := tasks.n.Load(); n != 1 {
		t.Fatalf("a second schedule while one is running must not start another worker: %d", n)
	}
	close(clock.gate)
	e.tasks.Wait()
	if e.s.Pending("r") {
		t.Fatal("the worker clears itself when it stops")
	}
}

func TestRecoverReportsAnUnreadableDebtList(t *testing.T) {
	t.Parallel()
	for name, extra := range map[string]string{
		"missing table": "DROP TABLE live_apply_debts",
		"null run id":   "INSERT INTO live_apply_debts (run_id, bot_id, baseline_rev, target_rev, created_at) VALUES (NULL,'b','base','next','t')",
	} {
		e := newEnv(t, "")
		e.raw(t, extra)
		tasks := e.withClock(t, &sleeps{Clock: apibotcore.NewLiveClock(), limit: 0})
		if err := e.s.Recover(testCtx); err == nil {
			t.Fatalf("%s: recover must report the failure", name)
		}
		if tasks.n.Load() != 0 {
			t.Fatalf("%s: nothing may be scheduled from a failed enumeration", name)
		}
	}
}

func TestAStampFailureAfterACommitIsAnError(t *testing.T) {
	t.Parallel()
	e := newEnv(t, failStamp)
	if err := e.s.store(testCtx, debt("r", "base", "next")); err != nil {
		t.Fatal(err)
	}
	if done, err := e.s.Retry(testCtx, "r"); done || err == nil {
		t.Fatalf("done=%v err=%v", done, err)
	}
	if e.status.count() != 0 {
		t.Fatal("an unstamped commit is not reported yet")
	}
	if got := e.text(t, runState); got != "claude-opus-5-5|base|next" {
		t.Fatalf("the snapshot is committed and live_rev waits for the stamp: %s", got)
	}
}

func TestARunDeletedRightAfterItsStampIsNotReported(t *testing.T) {
	t.Parallel()
	e := newEnv(t, "UPDATE runs SET live_rev='fresh' WHERE id='r';"+
		"CREATE TRIGGER vanish AFTER UPDATE OF launch_rev ON runs BEGIN DELETE FROM runs WHERE id = NEW.id; END;")
	done, err := e.s.Retry(testCtx, "r")
	if err != nil || !done {
		t.Fatalf("done=%v err=%v", done, err)
	}
	if e.status.count() != 0 {
		t.Fatal("a run that is gone has no bot to report")
	}
}
