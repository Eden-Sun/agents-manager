package reconcile

import (
	"context"
	"errors"
	"log/slog"
	"sync"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/gosafe"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

var ErrNotReady = errors.New("reconcile runner is missing a required dependency")

type Events interface {
	Emit(ctx context.Context, kind string, payload any) error
}

type HostFences interface {
	IsCurrent(ctx context.Context, fence ports.HostFence) bool
}

type BackgroundJobs interface {
	Refresh(ctx context.Context, run db.Run, kind string) bool
	Known(runID string) (uint32, bool)
}

type Lifecycle interface {
	RestartBot(ctx context.Context, botID string, opts ports.StartOpts, fence *ports.HostFence) (string, error)
	StartBot(ctx context.Context, botID string, opts ports.StartOpts) (string, error)
	RunAlive(ctx context.Context, run db.Run, bot db.Bot) bool
	MarkRunExited(ctx context.Context, runID, reason string)
	EmitBotStatus(ctx context.Context, botID string)
}

type SupervisorLock interface {
	LockSupervisor(ctx context.Context) (func(), error)
}

type tasks struct {
	mu     sync.Mutex
	ctx    context.Context
	cancel context.CancelFunc
	wg     sync.WaitGroup
	closed bool
}

func newTasks() *tasks {
	ctx, cancel := context.WithCancel(context.Background())
	return &tasks{ctx: ctx, cancel: cancel}
}

func (t *tasks) spawn(fn func(ctx context.Context)) bool {
	if t == nil {
		return false
	}
	t.mu.Lock()
	if t.closed {
		t.mu.Unlock()
		return false
	}
	t.wg.Add(1)
	t.mu.Unlock()
	go func() {
		defer gosafe.Recover("reconcile.tasks.spawn")
		defer t.wg.Done()
		fn(t.ctx)
	}()
	return true
}

func (t *tasks) close() {
	if t == nil {
		return
	}
	t.mu.Lock()
	t.closed = true
	t.mu.Unlock()
	t.cancel()
	t.wg.Wait()
}

func emit(ctx context.Context, ev Events, kind string, payload map[string]any) {
	if err := ev.Emit(ctx, kind, payload); err != nil && ctx.Err() == nil {
		slog.Warn("reconcile runner could not emit an event", "kind", kind, "error", err)
	}
}

func strOr(p *string) string {
	if p == nil {
		return ""
	}
	return *p
}

func nonEmpty(p *string) bool { return p != nil && *p != "" }

func scanCount(ctx context.Context, q db.CoreConn, stmt string, args ...any) (int64, error) {
	rows, err := q.QueryContext(ctx, stmt, args...)
	if err != nil {
		return 0, err
	}
	defer rows.Close()
	var n int64
	if rows.Next() {
		if err := rows.Scan(db.StrictDests(&n)...); err != nil {
			return 0, err
		}
	}
	return n, rows.Err()
}
