package db

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/schemaguard"
)

func quotaRows(t *testing.T, rw *sql.DB) int {
	t.Helper()
	var n int
	if err := rw.QueryRow("SELECT count(*) FROM quota_cache WHERE key LIKE 'tx-%'").Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestARollbackFailureIsReturnedLikeRustsRollbackQuestionMark(t *testing.T) {
	t.Parallel()
	rw := openRWForTest(t, makeDataDir(t, schemaguard.PinnedVersion))
	deferred := errors.New("deferred")
	disk := errors.New("disk I/O error")
	ctx := context.WithValue(testContext(), rollbackHookKey{}, func(*sql.Tx) error { return disk })
	err := WithWriteTx(ctx, rw, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, "INSERT INTO quota_cache (key, quota_json, updated_at) VALUES ('tx-a', '{}', 't')"); err != nil {
			return err
		}
		return deferred
	})
	if !errors.Is(err, ErrWriteTxRollback) || !errors.Is(err, disk) {
		t.Fatalf("rollback failure must surface: %v", err)
	}
	if errors.Is(err, deferred) {
		t.Fatal("a caller that treats its own sentinel as benign must not swallow the rollback failure")
	}
	if quotaRows(t, rw) != 0 {
		t.Fatal("nothing may be committed")
	}
	ok := context.WithValue(testContext(), rollbackHookKey{}, func(tx *sql.Tx) error { return tx.Rollback() })
	if err := WithWriteTx(ok, rw, func(*sql.Tx) error { return deferred }); err != deferred {
		t.Fatalf("a clean rollback returns the transaction's own error unchanged: %v", err)
	}
}

func TestATransactionAlreadyRolledBackByItsDeadlineIsStillABudgetError(t *testing.T) {
	t.Parallel()
	rw := openRWForTest(t, makeDataDir(t, schemaguard.PinnedVersion))
	expiry := &WriteTxExpiry{}
	ctx := WithWriteTxExpiry(context.Background(), expiry)
	err := WithWriteTx(ctx, rw, func(tx *sql.Tx) error {
		expiry.Fire()
		_, err := tx.ExecContext(context.Background(), "INSERT INTO quota_cache (key, quota_json, updated_at) VALUES ('tx-b', '{}', 't')")
		return err
	})
	if !errors.Is(err, ErrWriteTxBudget) || errors.Is(err, ErrWriteTxRollback) {
		t.Fatalf("driver rollback on deadline is ErrTxDone, not a rollback failure: %v", err)
	}
	if quotaRows(t, rw) != 0 {
		t.Fatal("nothing may be committed")
	}
}

func TestTheWriteBudgetIsConfigurablePerDatabaseAndZeroMeansNoLimitLikeRust(t *testing.T) {
	t.Parallel()
	rw := openRWForTest(t, makeDataDir(t, schemaguard.PinnedVersion))
	if got := writeTxBudgetOf(context.Background(), laneFor(rw)); got != writeTxBudget {
		t.Fatalf("default budget %v", got)
	}
	slow := func(ctx context.Context, key string, wait func(*sql.Tx)) error {
		return WithWriteTx(ctx, rw, func(tx *sql.Tx) error {
			wait(tx)
			_, err := tx.Exec("INSERT INTO quota_cache (key, quota_json, updated_at) VALUES (?, '{}', 't')", key)
			return err
		})
	}
	SetWriteTxBudget(rw, 30*time.Millisecond)
	if err := slow(context.Background(), "tx-c", untilRolledBack); !errors.Is(err, ErrWriteTxBudget) {
		t.Fatalf("configured budget must apply: %v", err)
	}
	SetWriteTxBudget(rw, 0)
	if err := slow(context.Background(), "tx-d", func(*sql.Tx) { time.Sleep(120 * time.Millisecond) }); err != nil {
		t.Fatalf("zero budget means no limit: %v", err)
	}
	if err := slow(WithWriteTxBudget(context.Background(), 30*time.Millisecond), "tx-e", untilRolledBack); !errors.Is(err, ErrWriteTxBudget) {
		t.Fatalf("a context budget still overrides the database setting: %v", err)
	}
	if quotaRows(t, rw) != 1 {
		t.Fatal("only the unlimited write commits")
	}
	other := openRWForTest(t, makeDataDir(t, schemaguard.PinnedVersion))
	if got := writeTxBudgetOf(context.Background(), laneFor(other)); got != writeTxBudget {
		t.Fatalf("the setting is per database: %v", got)
	}
}

type txFault struct{ sentinel error }

func (e txFault) Error() string        { return "tx fault" }
func (e txFault) Is(target error) bool { return target == e.sentinel }

func TestARollbackFailureNeverWrapsAnyErrorFromInsideTheTransaction(t *testing.T) {
	t.Parallel()
	rw := openRWForTest(t, makeDataDir(t, schemaguard.PinnedVersion))
	deferred := errors.New("api retention deferred")
	disk := errors.New("disk I/O error")
	ctx := context.WithValue(testContext(), rollbackHookKey{}, func(*sql.Tx) error { return disk })
	for name, inner := range map[string]error{
		"wrapped sentinel": fmt.Errorf("scan: %w", deferred),
		"joined sentinel":  errors.Join(errors.New("other"), deferred),
		"typed sentinel":   txFault{sentinel: deferred},
	} {
		err := WithWriteTx(ctx, rw, func(*sql.Tx) error { return inner })
		if !errors.Is(err, ErrWriteTxRollback) || !errors.Is(err, disk) {
			t.Fatal(name, err)
		}
		var fault txFault
		if errors.Is(err, deferred) || errors.As(err, &fault) {
			t.Fatal(name, "the rollback failure must not unwrap to the transaction's own error:", err)
		}
	}
}

func TestTheDefaultWriteBudgetIsExactlyTwoSeconds(t *testing.T) {
	t.Parallel()
	if writeTxBudget != 2*time.Second {
		t.Fatal(writeTxBudget)
	}
	rw := openRWForTest(t, makeDataDir(t, schemaguard.PinnedVersion))
	budget := writeTxBudgetOf(context.Background(), laneFor(rw))
	if budget != 2*time.Second {
		t.Fatal("a fresh database gets the 2 s budget:", budget)
	}
	start := time.Now()
	ctx, cancel := txContext(context.Background(), budget)
	defer cancel()
	deadline, ok := ctx.Deadline()
	if !ok || deadline.Before(start.Add(2*time.Second)) || deadline.After(time.Now().Add(2*time.Second)) {
		t.Fatal("the transaction deadline is 2 s out:", deadline.Sub(start), ok)
	}
}

func TestANonPositiveWriteBudgetMeansNoDeadline(t *testing.T) {
	t.Parallel()
	for _, d := range []time.Duration{0, -1, -time.Hour} {
		ctx, cancel := txContext(context.Background(), d)
		_, has := ctx.Deadline()
		cancel()
		if has {
			t.Fatal(d, "must not set a deadline")
		}
	}
	ctx, cancel := txContext(context.Background(), time.Nanosecond)
	_, has := ctx.Deadline()
	cancel()
	if !has {
		t.Fatal("the smallest positive budget still sets a deadline")
	}
	rw := openRWForTest(t, makeDataDir(t, schemaguard.PinnedVersion))
	slow := func(ctx context.Context, key string) error {
		return WithWriteTx(ctx, rw, func(tx *sql.Tx) error {
			time.Sleep(60 * time.Millisecond)
			_, err := tx.Exec("INSERT INTO quota_cache (key, quota_json, updated_at) VALUES (?, '{}', 't')", key)
			return err
		})
	}
	SetWriteTxBudget(rw, -time.Second)
	if err := slow(context.Background(), "tx-neg-db"); err != nil {
		t.Fatal("a negative database budget means no limit:", err)
	}
	SetWriteTxBudget(rw, 20*time.Millisecond)
	for _, d := range []time.Duration{0, -time.Second} {
		if err := slow(WithWriteTxBudget(context.Background(), d), "tx-ctx-"+d.String()); err != nil {
			t.Fatal(d, "a non-positive context budget lifts the database limit:", err)
		}
	}
	if quotaRows(t, rw) != 3 {
		t.Fatal("all unlimited writes commit")
	}
}

var errDriverRollback = errors.New("driver rollback failed")

type rollbackFailDriver struct{ entered chan struct{} }

func (d *rollbackFailDriver) Open(string) (driver.Conn, error) { return &rollbackFailConn{d: d}, nil }

type rollbackFailConn struct{ d *rollbackFailDriver }

func (c *rollbackFailConn) Prepare(string) (driver.Stmt, error) { return nil, errors.New("unused") }
func (c *rollbackFailConn) Close() error                        { return nil }
func (c *rollbackFailConn) Begin() (driver.Tx, error)           { return rollbackFailTx{c.d}, nil }

type rollbackFailTx struct{ d *rollbackFailDriver }

func (tx rollbackFailTx) Commit() error { return nil }
func (tx rollbackFailTx) Rollback() error {
	close(tx.d.entered)
	return errDriverRollback
}

func TestADeadlineRollbackThatFailsInsideTheDriverDoesNotSurfaceTheTransactionsSentinel(t *testing.T) {
	t.Parallel()
	drv := &rollbackFailDriver{entered: make(chan struct{})}
	fake := sql.OpenDB(connectorFor(drv))
	t.Cleanup(func() { fake.Close() })
	deferred := errors.New("api retention deferred")
	expiry := &WriteTxExpiry{}
	err := WithWriteTx(WithWriteTxExpiry(context.Background(), expiry), fake, func(*sql.Tx) error {
		expiry.Fire()
		select {
		case <-drv.entered:
		case <-time.After(5 * time.Second):
			t.Error("database/sql never rolled back at the deadline")
		}
		return deferred
	})
	if errors.Is(err, deferred) {
		t.Fatal("an unconfirmed deadline rollback must not look like the benign sentinel:", err)
	}
	if !errors.Is(err, ErrWriteTxBudget) || !errors.Is(err, context.DeadlineExceeded) {
		t.Fatal("still a budget error:", err)
	}
}

type driverConnector struct{ d driver.Driver }

func connectorFor(d driver.Driver) driver.Connector                    { return driverConnector{d} }
func (c driverConnector) Connect(context.Context) (driver.Conn, error) { return c.d.Open("") }
func (c driverConnector) Driver() driver.Driver                        { return c.d }

func TestAParentCancelledAfterTheBudgetsAutoRollbackStillHidesTheSentinel(t *testing.T) {
	t.Parallel()
	drv := &rollbackFailDriver{entered: make(chan struct{})}
	fake := sql.OpenDB(connectorFor(drv))
	t.Cleanup(func() { fake.Close() })
	deferred := errors.New("api retention deferred")
	parent, cancel := context.WithCancel(context.Background())
	defer cancel()
	expiry := &WriteTxExpiry{}
	err := WithWriteTx(WithWriteTxExpiry(parent, expiry), fake, func(*sql.Tx) error {
		expiry.Fire()
		select {
		case <-drv.entered:
		case <-time.After(5 * time.Second):
			t.Error("database/sql never rolled back at the deadline")
		}
		cancel()
		return deferred
	})
	if errors.Is(err, deferred) || !errors.Is(err, ErrWriteTxBudget) {
		t.Fatal("the budget fired first, so the unconfirmed rollback stays a budget error:", err)
	}
}

func TestAParentThatEndsBeforeTheBudgetKeepsItsOwnClassification(t *testing.T) {
	t.Parallel()
	rw := openRWForTest(t, makeDataDir(t, schemaguard.PinnedVersion))
	deferred := errors.New("deferred")
	cancelled, cancel := context.WithCancel(context.Background())
	err := WithWriteTx(WithWriteTxBudget(cancelled, time.Hour), rw, func(*sql.Tx) error {
		cancel()
		return deferred
	})
	if err != deferred {
		t.Fatal("a parent cancel is not a budget error:", err)
	}
	short := &expiringContext{Context: context.Background(), done: make(chan struct{})}
	err = WithWriteTx(WithWriteTxBudget(short, time.Hour), rw, func(*sql.Tx) error {
		short.expire()
		<-short.Done()
		return deferred
	})
	if err != deferred || errors.Is(err, ErrWriteTxBudget) {
		t.Fatal("the parent's own deadline is not the write budget:", err)
	}
}

func TestABudgetErrorKeepsTheSQLiteCodeButNotTheSentinel(t *testing.T) {
	t.Parallel()
	rw := openRWForTest(t, makeDataDir(t, schemaguard.PinnedVersion))
	if _, err := rw.Exec("INSERT INTO quota_cache (key, quota_json, updated_at) VALUES ('tx-dup', '{}', 't')"); err != nil {
		t.Fatal(err)
	}
	deferred := errors.New("deferred")
	constraint := func(err error) bool {
		c := SQLiteExtendedCode(err)
		return c == 1555 || c == 2067
	}
	expiry := &WriteTxExpiry{}
	violated := false
	err := WithWriteTx(WithWriteTxExpiry(context.Background(), expiry), rw, func(tx *sql.Tx) error {
		_, err := tx.Exec("INSERT INTO quota_cache (key, quota_json, updated_at) VALUES ('tx-dup', '{}', 't')")
		if err == nil {
			t.Error("duplicate key accepted")
		}
		violated = constraint(err)
		expiry.Fire()
		return fmt.Errorf("%w: %w", deferred, err)
	})
	if !violated {
		t.Fatal("the duplicate insert never ran inside its budget:", err)
	}
	if !errors.Is(err, ErrWriteTxBudget) || !errors.Is(err, context.DeadlineExceeded) {
		t.Fatal(err)
	}
	if !constraint(err) {
		t.Fatal("the driver's constraint code survives the budget wrapper:", SQLiteExtendedCode(err), err)
	}
	if errors.Is(err, deferred) {
		t.Fatal("but the transaction's own sentinel does not:", err)
	}
}

func TestAWriteThatOutlivesItsBudgetNeverCommitsEvenWhenItReturnsNil(t *testing.T) {
	t.Parallel()
	rw := openRWForTest(t, makeDataDir(t, schemaguard.PinnedVersion))
	late := func(ctx context.Context, end func()) error {
		return WithWriteTx(ctx, rw, func(tx *sql.Tx) error {
			if _, err := tx.Exec("INSERT INTO quota_cache (key, quota_json, updated_at) VALUES ('tx-late', '{}', 't')"); err != nil {
				return err
			}
			end()
			return nil
		})
	}
	expiry := &WriteTxExpiry{}
	err := late(WithWriteTxExpiry(context.Background(), expiry), expiry.Fire)
	if !errors.Is(err, ErrWriteTxBudget) || !errors.Is(err, context.DeadlineExceeded) || errors.Is(err, ErrWriteTxRollback) {
		t.Fatalf("over budget: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	err = late(ctx, cancel)
	if !errors.Is(err, context.Canceled) || errors.Is(err, ErrWriteTxBudget) || errors.Is(err, ErrWriteTxRollback) {
		t.Fatalf("the caller's own cancellation is not a budget error: %v", err)
	}
	if quotaRows(t, rw) != 0 {
		t.Fatal("nothing may be committed")
	}
	if err := late(context.Background(), func() {}); err != nil || quotaRows(t, rw) != 1 {
		t.Fatalf("a write inside its budget still commits: %v", err)
	}
}

func untilRolledBack(tx *sql.Tx) {
	for start := time.Now(); time.Since(start) < 10*time.Second; time.Sleep(time.Millisecond) {
		if _, err := tx.Exec("SELECT 1"); err != nil {
			return
		}
	}
}

type expiringContext struct {
	context.Context
	done chan struct{}
}

func (c *expiringContext) expire()               { close(c.done) }
func (c *expiringContext) Done() <-chan struct{} { return c.done }

func (c *expiringContext) Err() error {
	select {
	case <-c.done:
		return context.DeadlineExceeded
	default:
		return nil
	}
}
