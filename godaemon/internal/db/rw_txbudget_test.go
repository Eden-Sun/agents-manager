package db

import (
	"context"
	"database/sql"
	"errors"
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
	ctx := WithWriteTxBudget(context.Background(), 30*time.Millisecond)
	err := WithWriteTx(ctx, rw, func(tx *sql.Tx) error {
		time.Sleep(120 * time.Millisecond)
		_, err := tx.ExecContext(ctx, "INSERT INTO quota_cache (key, quota_json, updated_at) VALUES ('tx-b', '{}', 't')")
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
	slow := func(ctx context.Context, key string) error {
		return WithWriteTx(ctx, rw, func(tx *sql.Tx) error {
			time.Sleep(120 * time.Millisecond)
			_, err := tx.Exec("INSERT INTO quota_cache (key, quota_json, updated_at) VALUES (?, '{}', 't')", key)
			return err
		})
	}
	SetWriteTxBudget(rw, 30*time.Millisecond)
	if err := slow(context.Background(), "tx-c"); !errors.Is(err, ErrWriteTxBudget) {
		t.Fatalf("configured budget must apply: %v", err)
	}
	SetWriteTxBudget(rw, 0)
	if err := slow(context.Background(), "tx-d"); err != nil {
		t.Fatalf("zero budget means no limit: %v", err)
	}
	if err := slow(WithWriteTxBudget(context.Background(), 30*time.Millisecond), "tx-e"); !errors.Is(err, ErrWriteTxBudget) {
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
