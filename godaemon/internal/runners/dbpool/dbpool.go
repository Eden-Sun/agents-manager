package dbpool

import (
	"context"
	"database/sql"
	"errors"
	"log/slog"
	"time"
)

const (
	ProbeWait = 5 * time.Second
	Poll      = 30 * time.Second
)

var ErrPoolTimedOut = errors.New("pool timed out while waiting for an open connection")

type Runner struct {
	pool *sql.DB
	log  *slog.Logger
	wait func(context.Context, time.Duration) bool
}

func New(pool *sql.DB, log *slog.Logger) *Runner {
	if log == nil {
		log = slog.Default()
	}
	return &Runner{pool: pool, log: log, wait: wait}
}

func wait(ctx context.Context, d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}

func (r *Runner) Run(ctx context.Context) {
	for r.wait(ctx, Poll) {
		if r.pool.Stats().Idle > 0 {
			continue
		}
		Probe(ctx, r.pool, r.log, ProbeWait)
	}
}

func Probe(ctx context.Context, pool *sql.DB, log *slog.Logger, wait time.Duration) bool {
	started := time.Now()
	pctx, cancel := context.WithTimeout(ctx, wait)
	defer cancel()
	conn, err := pool.Conn(pctx)
	if err == nil {
		conn.Close()
		return true
	}
	if ctx.Err() != nil {
		return false
	}
	if errors.Is(err, context.DeadlineExceeded) {
		err = ErrPoolTimedOut
	}
	st := pool.Stats()
	log.Warn("sqlite pool acquisition failed; connections may be held or queries stalled",
		"consumer", "sqlite_pool_health", "error", err,
		"size", st.OpenConnections, "idle", st.Idle, "max", st.MaxOpenConnections,
		"waited_ms", time.Since(started).Milliseconds())
	return false
}
