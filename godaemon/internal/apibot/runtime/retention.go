package runtime

import (
	"context"
	"log/slog"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

const RetentionInterval = time.Hour

type Retention struct {
	Runtime *Runtime
	Store   *db.CoreStore
	Locks   ports.BotLock
	Clock   ports.Clock
}

func (t *Retention) Loop(ctx context.Context) {
	for {
		if err := t.Clock.Sleep(ctx, RetentionInterval); err != nil {
			return
		}
		t.Tick(ctx)
	}
}

func (t *Retention) Tick(ctx context.Context) {
	if err := t.ScanOnce(ctx); err != nil {
		slog.Warn("API retention deferred", "reason", retentionStorage)
	}
}

func (t *Retention) ScanOnce(ctx context.Context) error {
	return RetentionScanOnce(ctx, t.Runtime, t.Store, t.Locks)
}
