package schedules

import (
	"context"
	"log/slog"
	"sync"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/schedcore"
)

type Unclassified struct{}

var _ schedcore.Model = Unclassified{}

func (Unclassified) Classify(context.Context, string) (string, bool) { return "", false }

type BaseNotPorted struct {
	seen sync.Map
}

var _ BaseDispatcher = (*BaseNotPorted)(nil)

func (b *BaseNotPorted) Dispatch(_ context.Context, occurrenceID string) {
	if _, dup := b.seen.LoadOrStore(occurrenceID, struct{}{}); dup {
		return
	}
	slog.Warn("from-base dispatch failed; ledger keeps it pending", "occurrence", occurrenceID, "error", "base_snapshot_not_ported")
}
