package runstate

import (
	"context"
	"database/sql"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports/portstest"
)

type settleRig struct {
	store *db.CoreStore
	conn  *sql.DB
	clock *portstest.FakeClock
	tasks *portstest.FakeBgTasks
	locks *portstest.FakeBotLock

	mu         sync.Mutex
	statuses   []ports.BotID
	reconciled []ports.HostID
	finished   []ports.RunID
	reconcile  func(ctx context.Context, host ports.HostID) error
	finish     func(ctx context.Context, runID ports.RunID)
}

func newSettleRig(t *testing.T) (*settleRig, *Settler) {
	t.Helper()
	store, conn := open(t)
	r := &settleRig{
		store: store,
		conn:  conn,
		clock: portstest.NewFakeClock(1_700_000_000_000),
		tasks: &portstest.FakeBgTasks{},
		locks: portstest.NewFakeBotLock(),
	}
	s, err := NewSettler(SettleDeps{
		Store: store,
		Locks: r.locks,
		Clock: r.clock,
		Tasks: r.tasks,
		Status: func(_ context.Context, bot ports.BotID) {
			r.mu.Lock()
			defer r.mu.Unlock()
			r.statuses = append(r.statuses, bot)
		},
		Reconcile: func(ctx context.Context, host ports.HostID) error {
			r.mu.Lock()
			r.reconciled = append(r.reconciled, host)
			fn := r.reconcile
			r.mu.Unlock()
			if fn != nil {
				return fn(ctx, host)
			}
			return nil
		},
		Finish: func(ctx context.Context, runID ports.RunID) {
			r.mu.Lock()
			r.finished = append(r.finished, runID)
			fn := r.finish
			r.mu.Unlock()
			if fn != nil {
				fn(ctx, runID)
			}
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(r.tasks.Wait)
	return r, s
}

func (r *settleRig) exec(t *testing.T, stmt string) {
	t.Helper()
	if _, err := r.conn.Exec(stmt); err != nil {
		t.Fatal(err)
	}
}

func (r *settleRig) state(t *testing.T, runID string) string {
	t.Helper()
	var s string
	if err := r.conn.QueryRow("SELECT state FROM runs WHERE id = ?", runID).Scan(&s); err != nil {
		t.Fatal(err)
	}
	return s
}

func (r *settleRig) counts() (statuses, reconciled, finished int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.statuses), len(r.reconciled), len(r.finished)
}

func (r *settleRig) tick(d time.Duration) {
	r.clock.BlockUntilWaiters(1)
	r.clock.Advance(d)
}

func TestNewSettlerRequiresEveryDependency(t *testing.T) {
	if _, err := NewSettler(SettleDeps{}); err == nil {
		t.Fatal("empty deps accepted")
	}
}

func TestSettlePendingFollowsTheKind(t *testing.T) {
	cases := []struct {
		how   Settle
		state string
		want  bool
	}{
		{Settle{Kind: SettleReconcile, Stuck: "starting"}, "starting", true},
		{Settle{Kind: SettleReconcile, Stuck: "starting"}, "running", false},
		{Settle{Kind: SettleFinishStop}, "stopping", true},
		{Settle{Kind: SettleFinishStop}, "exited", true},
		{Settle{Kind: SettleFinishStop}, "stopped", false},
		{Settle{Kind: SettleBackToRunning}, "stopping", true},
		{Settle{Kind: SettleBackToRunning}, "running", false},
		{Settle{Kind: SettleRelabel, From: "exited", To: "stopped"}, "exited", true},
		{Settle{Kind: SettleRelabel, From: "exited", To: "stopped"}, "stopped", false},
		{Settle{Kind: "unknown"}, "running", false},
	}
	for _, c := range cases {
		if got := c.how.Pending(c.state); got != c.want {
			t.Errorf("%+v.Pending(%q) = %v; want %v", c.how, c.state, got, c.want)
		}
	}
}

func TestOnceIsDoneForAMissingOrAlreadySettledRunWithoutSideEffects(t *testing.T) {
	r, s := newSettleRig(t)
	ctx := context.Background()
	if !s.Once(ctx, "nope", Settle{Kind: SettleFinishStop}) {
		t.Fatal("missing run is not settled")
	}
	if !s.Once(ctx, "r", Settle{Kind: SettleBackToRunning}) {
		t.Fatal("running run still pending for back_to_running")
	}
	if a, b, c := r.counts(); a+b+c != 0 {
		t.Fatalf("side effects on a settled run: status=%d reconcile=%d finish=%d", a, b, c)
	}
}

func TestOnceBackToRunningMovesAStoppingRunAndClearsItsSleep(t *testing.T) {
	r, s := newSettleRig(t)
	r.exec(t, "UPDATE runs SET state='stopping' WHERE id='r'; INSERT INTO bot_sleeps (bot_id, slept_at) VALUES ('b','t')")
	if !s.Once(context.Background(), "r", Settle{Kind: SettleBackToRunning}) {
		t.Fatal("not settled")
	}
	if got := r.state(t, "r"); got != "running" {
		t.Fatalf("state = %q", got)
	}
	var n int
	if err := r.conn.QueryRow("SELECT COUNT(*) FROM bot_sleeps").Scan(&n); err != nil || n != 0 {
		t.Fatalf("bot_sleeps left = %d, %v", n, err)
	}
	if st, _, _ := r.counts(); st != 1 {
		t.Fatalf("status pushes = %d", st)
	}
}

func TestOnceBackToRunningReportsAFailedWriteAsPending(t *testing.T) {
	r, s := newSettleRig(t)
	r.exec(t, "UPDATE runs SET state='stopping' WHERE id='r'")
	refuse(t, r.conn, "running")
	if s.Once(context.Background(), "r", Settle{Kind: SettleBackToRunning}) {
		t.Fatal("a refused write counted as settled")
	}
	if st, _, _ := r.counts(); st != 0 {
		t.Fatalf("status pushed after a failed write: %d", st)
	}
}

func TestOnceRelabelAppliesOnlyWhenNoNewerRunIsActive(t *testing.T) {
	r, s := newSettleRig(t)
	how := Settle{Kind: SettleRelabel, From: "exited", To: "stopped"}
	r.exec(t, "UPDATE runs SET state='exited' WHERE id='r'")

	refuse(t, r.conn, "stopped")
	if s.Once(context.Background(), "r", how) {
		t.Fatal("a refused relabel counted as settled")
	}
	r.exec(t, "DROP TRIGGER refuse_stopped")

	r.exec(t, "INSERT INTO runs (id, bot_id, state, agent_status, started_at) VALUES ('r2','b','running','idle','t')")
	if !s.Once(context.Background(), "r", how) {
		t.Fatal("a relabel lost to a newer run must stop retrying")
	}
	if got := r.state(t, "r"); got != "exited" {
		t.Fatalf("old run relabelled under a newer active run: %q", got)
	}
	if st, _, _ := r.counts(); st != 0 {
		t.Fatalf("status pushed for a lost relabel: %d", st)
	}

	r.exec(t, "UPDATE runs SET state='stopped' WHERE id='r2'")
	if !s.Once(context.Background(), "r", how) {
		t.Fatal("relabel not settled")
	}
	if got := r.state(t, "r"); got != "stopped" {
		t.Fatalf("state = %q", got)
	}
	if st, _, _ := r.counts(); st != 1 {
		t.Fatalf("status pushes = %d", st)
	}
}

func TestOnceGivesUpWhileTheBotLockCannotBeTaken(t *testing.T) {
	r, s := newSettleRig(t)
	r.exec(t, "UPDATE runs SET state='stopping' WHERE id='r'")
	held, ok := r.locks.TryLockBot("b")
	if !ok {
		t.Fatal("setup: lock")
	}
	defer held.Unlock()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if s.Once(ctx, "r", Settle{Kind: SettleBackToRunning}) {
		t.Fatal("settled without the bot lock")
	}
	if got := r.state(t, "r"); got != "stopping" {
		t.Fatalf("state moved without the lock: %q", got)
	}
}

func TestOnceReconcileAsksTheRunsHostAndChecksTheResult(t *testing.T) {
	r, s := newSettleRig(t)
	r.exec(t, "UPDATE projects SET host='lab' WHERE id='p'; UPDATE runs SET state='starting' WHERE id='r'")
	how := Settle{Kind: SettleReconcile, Stuck: "starting"}

	r.reconcile = func(context.Context, ports.HostID) error { return errors.New("host down") }
	if s.Once(context.Background(), "r", how) {
		t.Fatal("settled while the run is still stuck")
	}
	r.mu.Lock()
	r.reconcile = func(context.Context, ports.HostID) error {
		_, err := r.conn.Exec("UPDATE runs SET state='running' WHERE id='r'")
		return err
	}
	r.mu.Unlock()
	if !s.Once(context.Background(), "r", how) {
		t.Fatal("not settled after a reconcile moved the run")
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.reconciled) != 2 || r.reconciled[0] != "lab" || r.reconciled[1] != "lab" {
		t.Fatalf("reconciled hosts = %v", r.reconciled)
	}
}

func TestOnceFinishStopCallsFinishAndReadsTheStateBack(t *testing.T) {
	r, s := newSettleRig(t)
	r.exec(t, "UPDATE runs SET state='stopping' WHERE id='r'")
	how := Settle{Kind: SettleFinishStop}
	if s.Once(context.Background(), "r", how) {
		t.Fatal("settled though finish left the run stopping")
	}
	r.mu.Lock()
	r.finish = func(context.Context, ports.RunID) {
		_, _ = r.conn.Exec("UPDATE runs SET state='stopped' WHERE id='r'")
	}
	r.mu.Unlock()
	if !s.Once(context.Background(), "r", how) {
		t.Fatal("not settled after finish stopped the run")
	}
	if _, _, fin := r.counts(); fin != 2 {
		t.Fatalf("finish calls = %d", fin)
	}
}

func TestScheduleRetriesOnTheBackoffUntilTheRunSettles(t *testing.T) {
	r, s := newSettleRig(t)
	r.exec(t, "UPDATE runs SET state='stopping' WHERE id='r'")
	refuse(t, r.conn, "running")
	how := Settle{Kind: SettleBackToRunning}

	s.Schedule("r", how)
	s.Schedule("r", how)
	r.clock.BlockUntilWaiters(1)
	if w := r.clock.Waiters(); w != 1 {
		t.Fatalf("a second Schedule for the same run and kind started another retry loop: %d waiters", w)
	}
	r.clock.Advance(time.Second)
	if got := r.state(t, "r"); got != "stopping" {
		t.Fatalf("retried before the first delay: %q", got)
	}
	r.clock.Advance(time.Second)
	r.tick(0)
	if got := r.state(t, "r"); got != "stopping" {
		t.Fatalf("state = %q", got)
	}

	r.exec(t, "DROP TRIGGER refuse_running")
	r.tick(5 * time.Second)
	r.tasks.Wait()
	if got := r.state(t, "r"); got != "running" {
		t.Fatalf("state after the second retry = %q", got)
	}
	if st, _, _ := r.counts(); st != 1 {
		t.Fatalf("status pushes = %d", st)
	}

	r.exec(t, "UPDATE runs SET state='stopping' WHERE id='r'")
	s.Schedule("r", how)
	r.tick(2 * time.Second)
	r.tasks.Wait()
	if got := r.state(t, "r"); got != "running" {
		t.Fatalf("a finished retry loop kept the key claimed; state = %q", got)
	}
}

func TestScheduleGivesUpAfterTheLastDelay(t *testing.T) {
	r, s := newSettleRig(t)
	r.exec(t, "UPDATE runs SET state='stopping' WHERE id='r'")
	refuse(t, r.conn, "running")
	s.Schedule("r", Settle{Kind: SettleBackToRunning})
	for _, d := range settleDelays {
		r.tick(d)
	}
	r.tasks.Wait()
	if got := r.state(t, "r"); got != "stopping" {
		t.Fatalf("state = %q", got)
	}
	r.exec(t, "DROP TRIGGER refuse_running")
	s.Schedule("r", Settle{Kind: SettleBackToRunning})
	r.tick(settleDelays[0])
	r.tasks.Wait()
	if got := r.state(t, "r"); got != "running" {
		t.Fatalf("the key stayed claimed after giving up; state = %q", got)
	}
}
