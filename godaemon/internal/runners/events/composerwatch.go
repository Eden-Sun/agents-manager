package events

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

const (
	KindComposerDraft  = "composer_draft"
	composerAnnounced  = 256
	composerEmptyReads = 2

	sqlDeliveryInProgress = "SELECT COUNT(*) FROM turns WHERE conversation_id=? AND status IN ('queued','in_flight')"
)

var composerProbes = []time.Duration{1500 * time.Millisecond, 4 * time.Second, 9 * time.Second}

type ComposerWatchDeps struct {
	Store    *db.CoreStore
	Clock    ports.Clock
	Tasks    ports.BgTasks
	Lifetime context.Context
	Present  func(ctx context.Context, run db.Run) (present, readable bool)
	Emit     func(ctx context.Context, kind string, payload any)
}

type ComposerWatch struct {
	d    ComposerWatchDeps
	mu   sync.Mutex
	seen map[string]struct{}
}

var _ ComposerDraftWatch = (*ComposerWatch)(nil)

func NewComposerWatch(d ComposerWatchDeps) (*ComposerWatch, error) {
	if d.Store == nil || d.Clock == nil || d.Tasks == nil || d.Lifetime == nil || d.Present == nil || d.Emit == nil {
		return nil, errors.New("composer draft watch: every dependency is required")
	}
	return &ComposerWatch{d: d, seen: map[string]struct{}{}}, nil
}

func (w *ComposerWatch) mark(runID string) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	if _, ok := w.seen[runID]; ok {
		return false
	}
	if len(w.seen) >= composerAnnounced {
		clear(w.seen)
	}
	w.seen[runID] = struct{}{}
	return true
}

func (w *ComposerWatch) forget(runID string) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	_, ok := w.seen[runID]
	delete(w.seen, runID)
	return ok
}

func (w *ComposerWatch) announce(ctx context.Context, run db.Run, present bool) {
	w.d.Emit(ctx, KindComposerDraft, map[string]any{"bot_id": run.BotID, "run_id": run.ID, "present": present})
}

func (w *ComposerWatch) deliveryInProgress(ctx context.Context, bot string) bool {
	conv, err := db.EnsureConversationID(ctx, w.d.Store, bot)
	if err != nil {
		return true
	}
	var n int64
	err = w.d.Store.Read(func(q db.CoreConn) error {
		rows, err := q.QueryContext(ctx, sqlDeliveryInProgress, conv)
		if err != nil {
			return err
		}
		defer rows.Close()
		if rows.Next() {
			if err := rows.Scan(db.StrictDests(&n)...); err != nil {
				return err
			}
		}
		return rows.Err()
	})
	return err != nil || n > 0
}

func (w *ComposerWatch) OnNotIdle(run db.Run) {
	if w.forget(run.ID) {
		w.d.Tasks.Go(w.d.Lifetime, "composer draft gone", func(ctx context.Context) { w.announce(ctx, run, false) })
	}
}

func (w *ComposerWatch) OnIdle(run db.Run) {
	w.d.Tasks.Go(w.d.Lifetime, "composer draft watch", func(ctx context.Context) { w.watch(ctx, run.ID) })
}

func (w *ComposerWatch) watch(ctx context.Context, runID string) {
	var waited time.Duration
	empties := 0
	for _, at := range composerProbes {
		if w.d.Clock.Sleep(ctx, at-waited) != nil {
			return
		}
		waited = at
		run, err := Store{S: w.d.Store}.RunByID(ctx, runID)
		if err != nil || run == nil {
			return
		}
		if run.State != "running" {
			w.forget(runID)
			return
		}
		if run.AgentStatus != "idle" {
			return
		}
		if w.deliveryInProgress(ctx, run.BotID) {
			continue
		}
		present, readable := w.d.Present(ctx, *run)
		switch {
		case !readable:
		case present:
			if w.mark(runID) {
				w.announce(ctx, *run, true)
			}
			return
		case w.forget(runID):
			w.announce(ctx, *run, false)
			return
		default:
			if empties++; empties >= composerEmptyReads {
				return
			}
		}
	}
}
