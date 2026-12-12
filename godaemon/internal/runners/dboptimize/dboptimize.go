package dboptimize

import (
	"context"
	"database/sql"
	"fmt"
	"log/slog"
	"time"
)

const (
	Every        = 24 * time.Hour
	AnalysisRows = 1000
)

func Optimize(ctx context.Context, pool *sql.DB) error {
	conn, err := pool.Conn(ctx)
	if err != nil {
		return err
	}
	defer conn.Close()
	if _, err := conn.ExecContext(ctx, fmt.Sprintf("PRAGMA analysis_limit = %d", AnalysisRows)); err != nil {
		return err
	}
	_, err = conn.ExecContext(ctx, "PRAGMA optimize")
	return err
}

type Runner struct {
	pool     *sql.DB
	log      *slog.Logger
	optimize func(context.Context, *sql.DB) error
	wait     func(context.Context, time.Duration) bool
}

func New(pool *sql.DB, log *slog.Logger) *Runner {
	if log == nil {
		log = slog.Default()
	}
	return &Runner{pool: pool, log: log, optimize: Optimize, wait: wait}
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
	for {
		if err := r.optimize(ctx, r.pool); err != nil && ctx.Err() == nil {
			r.log.Warn("PRAGMA optimize failed", "error", err)
		}
		if !r.wait(ctx, Every) {
			return
		}
	}
}
