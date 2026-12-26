package db

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/schemaguard"

	"modernc.org/sqlite"
)

const rwDriverName = "agm-sqlite-rw"

const maxWriteConns = 1

var forbiddenWriteTables = map[string]bool{
	"runs":           true,
	"turns":          true,
	"messages":       true,
	"bots":           true,
	"projects":       true,
	"conversations":  true,
	"relay_requests": true,
}

var readOnlyPragmaWithArg = map[string]bool{
	"table_info":        true,
	"table_xinfo":       true,
	"table_list":        true,
	"index_list":        true,
	"index_info":        true,
	"index_xinfo":       true,
	"foreign_key_list":  true,
	"foreign_key_check": true,
	"integrity_check":   true,
	"quick_check":       true,
}

const (
	SQLiteBusy       = 5
	SQLiteConstraint = 19
)

const SQLiteBusySnapshot = 517

const writeTxBudget = 2 * time.Second

var writeYield = 5 * time.Millisecond

var ErrWriteTxBudget = errors.New("寫入交易超過時間上限")

var ErrWriteTxBegin = errors.New("寫入交易開不起來")

var ErrWriteTxRollback = errors.New("寫入交易回滾失敗")

type writeTxBudgetKey struct{}

func WithWriteTxBudget(ctx context.Context, d time.Duration) context.Context {
	return context.WithValue(ctx, writeTxBudgetKey{}, d)
}

func writeTxBudgetOf(ctx context.Context, lane *writeLane) time.Duration {
	if d, ok := ctx.Value(writeTxBudgetKey{}).(time.Duration); ok {
		return d
	}
	return time.Duration(lane.budget.Load())
}

func SetWriteTxBudget(db *sql.DB, d time.Duration) {
	laneFor(db).budget.Store(int64(d))
}

type writeTxExpiryKey struct{}

type WriteTxExpiry struct {
	After func(callbackErr error) bool
	fire  atomic.Pointer[context.CancelCauseFunc]
}

func (e *WriteTxExpiry) Fire() {
	if fire := e.fire.Load(); fire != nil {
		(*fire)(errBudgetFired)
	}
}

func WithWriteTxExpiry(ctx context.Context, e *WriteTxExpiry) context.Context {
	return context.WithValue(ctx, writeTxExpiryKey{}, e)
}

type rollbackHookKey struct{}

func rollbackOf(ctx context.Context, tx *sql.Tx) error {
	if hook, ok := ctx.Value(rollbackHookKey{}).(func(*sql.Tx) error); ok {
		return hook(tx)
	}
	return tx.Rollback()
}

var rwDriver = &sqlite.Driver{}

func init() {
	rwDriver.RegisterConnectionHook(func(conn sqlite.ExecQuerierContext, _ string) error {
		r, ok := conn.(sqlite.AuthorizerRegisterer)
		if !ok {
			return errors.New("sqlite 連線不支援 authorizer，拒絕開寫入池")
		}
		return r.RegisterAuthorizer(authorizeWrite)
	})
	sql.Register(rwDriverName, rwDriver)
}

func authorizeWrite(action sqlite.AuthorizerActionCode, arg1, arg2, _, _ string) sqlite.AuthorizerReturnCode {
	return authorizeWith(forbiddenWriteTables, action, arg1, arg2)
}

func authorizeWith(forbidden map[string]bool, action sqlite.AuthorizerActionCode, arg1, arg2 string) sqlite.AuthorizerReturnCode {
	switch action {
	case sqlite.AuthInsert, sqlite.AuthUpdate, sqlite.AuthDelete:
		if forbidden[arg1] {
			return sqlite.AuthorizerDeny
		}
	case sqlite.AuthCreateIndex, sqlite.AuthCreateTable, sqlite.AuthCreateTempIndex, sqlite.AuthCreateTempTable,
		sqlite.AuthCreateTempTrigger, sqlite.AuthCreateTempView, sqlite.AuthCreateTrigger, sqlite.AuthCreateView,
		sqlite.AuthDropIndex, sqlite.AuthDropTable, sqlite.AuthDropTempIndex, sqlite.AuthDropTempTable,
		sqlite.AuthDropTempTrigger, sqlite.AuthDropTempView, sqlite.AuthDropTrigger, sqlite.AuthDropView,
		sqlite.AuthAlterTable, sqlite.AuthReindex, sqlite.AuthAnalyze, sqlite.AuthAttach, sqlite.AuthDetach,
		sqlite.AuthCreateVTable, sqlite.AuthDropVTable:
		return sqlite.AuthorizerDeny
	case sqlite.AuthPragma:
		if arg2 != "" && !readOnlyPragmaWithArg[arg1] {
			return sqlite.AuthorizerDeny
		}
	case sqlite.AuthRead, sqlite.AuthSelect, sqlite.AuthTransaction, sqlite.AuthFunction, sqlite.AuthSavepoint, sqlite.AuthRecursive:
	}
	return sqlite.AuthorizerOK
}

func checkDSNPath(path string) error {
	if strings.ContainsAny(path, "?#%") {
		return fmt.Errorf("資料庫路徑含 ?、# 或 %%（file: URI 會解碼），無法組成 DSN：%s", path)
	}
	return nil
}

func RWDSN(path string) (string, error) {
	if err := checkDSNPath(path); err != nil {
		return "", err
	}
	return "file:" + path +
		"?mode=rw" +
		"&_pragma=busy_timeout(10000)" +
		"&_pragma=foreign_keys(1)" +
		"&_pragma=synchronous(NORMAL)" +
		"&_pragma=journal_mode(WAL)" +
		"&_pragma=mmap_size(1073741824)" +
		"&_txlock=immediate", nil
}

func OpenRW(dataDir string) (*sql.DB, error) {
	return OpenRWFile(Path(dataDir))
}

func OpenRWFile(path string) (*sql.DB, error) {
	if _, err := os.Stat(path); err != nil {
		return nil, fmt.Errorf("開啟寫入資料庫：%w", err)
	}
	dsn, err := RWDSN(path)
	if err != nil {
		return nil, err
	}
	db, err := sql.Open(rwDriverName, dsn)
	if err != nil {
		return nil, fmt.Errorf("開啟寫入資料庫：%w", err)
	}
	db.SetMaxOpenConns(maxWriteConns)
	ctx, cancel := openContext()
	defer cancel()
	if err := db.PingContext(ctx); err != nil {
		db.Close()
		return nil, fmt.Errorf("連線寫入資料庫 %s：%w", path, err)
	}
	if err := schemaguard.Check(ctx, db); err != nil {
		db.Close()
		return nil, fmt.Errorf("schema 守門未通過 %s：%w", path, err)
	}
	return db, nil
}

type writeLane struct {
	sem     chan struct{}
	nextAt  time.Time
	budget  atomic.Int64
	unpaced atomic.Bool
}

func (l *writeLane) pace() time.Duration {
	if l.unpaced.Load() {
		return 0
	}
	return writeYield
}

var lanes sync.Map

func laneFor(db *sql.DB) *writeLane {
	if v, ok := lanes.Load(db); ok {
		return v.(*writeLane)
	}
	fresh := &writeLane{sem: make(chan struct{}, 1)}
	fresh.budget.Store(int64(writeTxBudget))
	v, _ := lanes.LoadOrStore(db, fresh)
	return v.(*writeLane)
}

func WithWriteTx(ctx context.Context, db *sql.DB, fn func(*sql.Tx) error, afterCommit ...func(context.Context) error) error {
	if err := commitWrite(ctx, db, fn); err != nil {
		return err
	}
	for _, act := range afterCommit {
		if err := act(ctx); err != nil {
			slog.Warn("寫入交易 commit 後的通知失敗（資料已提交）", "error", err)
		}
	}
	return nil
}

func commitWrite(ctx context.Context, db *sql.DB, fn func(*sql.Tx) error) error {
	lane := laneFor(db)
	select {
	case lane.sem <- struct{}{}:
	case <-ctx.Done():
		return fmt.Errorf("%w: %w", ErrWriteTxBegin, ctx.Err())
	}
	defer func() { <-lane.sem }()
	if wait := time.Until(lane.nextAt); wait > 0 {
		t := time.NewTimer(wait)
		select {
		case <-t.C:
		case <-ctx.Done():
			t.Stop()
			return fmt.Errorf("%w: %w", ErrWriteTxBegin, ctx.Err())
		}
	}
	defer func() { lane.nextAt = time.Now().Add(lane.pace()) }()

	base := ctx
	expiry, _ := ctx.Value(writeTxExpiryKey{}).(*WriteTxExpiry)
	if expiry != nil {
		expirable, fire := context.WithCancelCause(ctx)
		defer fire(nil)
		expiry.fire.Store(&fire)
		base = expirable
	}
	txctx, cancel := txContext(base, writeTxBudgetOf(ctx, lane))
	defer cancel()
	tx, err := db.BeginTx(txctx, nil)
	if err != nil {
		return fmt.Errorf("%w: %w", ErrWriteTxBegin, budgetErr(ctx, txctx, err))
	}
	defer func() { _ = tx.Rollback() }()
	err = fn(tx)
	if expiry != nil && expiry.After != nil && expiry.After(err) {
		expiry.Fire()
	}
	if err == nil {
		err = txctx.Err()
	}
	if err != nil {
		if rerr := rollbackOf(ctx, tx); rerr != nil && !errors.Is(rerr, sql.ErrTxDone) {
			return fmt.Errorf("%w: %w（交易內錯誤：%v）", ErrWriteTxRollback, rerr, err)
		}
		return budgetErr(ctx, txctx, err)
	}
	if err := tx.Commit(); err != nil {
		return budgetErr(ctx, txctx, err)
	}
	return nil
}

var errBudgetFired = errors.New("write tx budget fired")

func txContext(ctx context.Context, budget time.Duration) (context.Context, context.CancelFunc) {
	if budget > 0 {
		return context.WithTimeoutCause(ctx, budget, errBudgetFired)
	}
	return context.WithCancel(ctx)
}

type budgetError struct {
	inner  error
	driver *sqlite.Error
}

func (e *budgetError) Error() string {
	return fmt.Sprintf("%v: %v（交易內錯誤：%v）", ErrWriteTxBudget, context.DeadlineExceeded, e.inner)
}

func (e *budgetError) Unwrap() []error {
	out := []error{ErrWriteTxBudget, context.DeadlineExceeded}
	if e.driver != nil {
		out = append(out, e.driver)
	}
	return out
}

func budgetErr(_, txctx context.Context, err error) error {
	if !errors.Is(context.Cause(txctx), errBudgetFired) {
		return err
	}
	be := &budgetError{inner: err}
	errors.As(err, &be.driver)
	return be
}

func SQLiteExtendedCode(err error) int {
	var serr *sqlite.Error
	if errors.As(err, &serr) {
		return serr.Code()
	}
	return 0
}

func SQLiteCode(err error) int {
	return SQLiteExtendedCode(err) & 0xff
}
