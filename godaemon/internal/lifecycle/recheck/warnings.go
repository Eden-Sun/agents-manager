package recheck

import (
	"context"
	"sync"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

const sqlRunOfTurn = "SELECT r.id,r.bot_id FROM turns t JOIN runs r ON r.id=t.run_id WHERE t.id=?"

type ComposerWarnings struct {
	mu   sync.Mutex
	runs map[string]struct{}
}

func NewComposerWarnings() *ComposerWarnings {
	return &ComposerWarnings{runs: map[string]struct{}{}}
}

func (w *ComposerWarnings) ComposerWarning(run string) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	_, ok := w.runs[run]
	return ok
}

func (w *ComposerWarnings) MarkComposerWarning(run ports.RunID) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	if _, ok := w.runs[string(run)]; ok {
		return false
	}
	w.runs[string(run)] = struct{}{}
	return true
}

func (w *ComposerWarnings) Clear(run string) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	_, ok := w.runs[run]
	delete(w.runs, run)
	return ok
}

func (w *ComposerWarnings) Retain(active []string) {
	keep := make(map[string]struct{}, len(active))
	for _, id := range active {
		keep[id] = struct{}{}
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	for id := range w.runs {
		if _, ok := keep[id]; !ok {
			delete(w.runs, id)
		}
	}
}

func (w *ComposerWarnings) empty() bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	return len(w.runs) == 0
}

type StatusEmitter interface {
	EmitBotStatus(ctx context.Context, bot string)
}

func (w *ComposerWarnings) ClearAfterDelivery(ctx context.Context, store *db.CoreStore, emit StatusEmitter, turn string) {
	if w.empty() {
		return
	}
	var run, bot string
	err := store.Read(func(q db.CoreConn) error {
		return queryRow(ctx, q, sqlRunOfTurn, []any{turn}, &run, &bot)
	})
	if err != nil {
		return
	}
	if w.Clear(run) {
		emit.EmitBotStatus(ctx, bot)
	}
}
