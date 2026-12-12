package composerwatch

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/composerdraft"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

const (
	announcedMax        = 256
	deliveryInFlightSQL = "SELECT COUNT(*) FROM turns WHERE conversation_id=? AND status IN ('queued','in_flight')"
)

var errNoCount = errors.New("composerwatch: turn count returned no row")

var probes = []time.Duration{1500 * time.Millisecond, 4 * time.Second, 9 * time.Second}

type Deps struct {
	Store    *db.CoreStore
	Clock    ports.Clock
	Tasks    ports.BgTasks
	Lifetime context.Context
	Pane     func(ctx context.Context, run db.Run) (composerdraft.Pane, bool)
	Snapshot func(ctx context.Context, p composerdraft.Pane, run db.Run, bot db.Bot) (map[string]any, error)
	Emit     func(ctx context.Context, kind string, payload map[string]any)
}

type Watcher struct {
	d         Deps
	mu        sync.Mutex
	announced map[ports.RunID]struct{}
}

func New(d Deps) (*Watcher, error) {
	if d.Store == nil || d.Clock == nil || d.Tasks == nil || d.Lifetime == nil || d.Pane == nil || d.Snapshot == nil || d.Emit == nil {
		return nil, errors.New("composerwatch: missing dependency")
	}
	return &Watcher{d: d, announced: map[ports.RunID]struct{}{}}, nil
}

func (w *Watcher) probe(ctx context.Context, run db.Run) (present, known bool) {
	var bot *db.Bot
	if err := w.d.Store.Read(func(q db.CoreConn) (err error) {
		bot, err = db.Fetch[db.Bot](ctx, q, run.BotID)
		return err
	}); err != nil || bot == nil || len(composerdraft.Actions(bot.Kind)) == 0 {
		return false, false
	}
	pane, ok := w.d.Pane(ctx, run)
	if !ok {
		return false, false
	}
	snap, err := w.d.Snapshot(ctx, pane, run, *bot)
	if err != nil {
		return false, false
	}
	state, ok := snap["state"].(string)
	if !ok {
		return false, false
	}
	_, token := snap["draft_token"].(string)
	return state == "draft" && token, true
}

func (w *Watcher) announce(ctx context.Context, run db.Run, present bool) {
	w.d.Emit(ctx, "composer_draft", map[string]any{"bot_id": run.BotID, "run_id": run.ID, "present": present})
}

func (w *Watcher) deliveryInProgress(ctx context.Context, bot ports.BotID) bool {
	conv, err := db.EnsureConversationID(ctx, w.d.Store, bot)
	if err != nil {
		return true
	}
	var n int64
	if err := w.d.Store.Read(func(q db.CoreConn) error {
		rows, err := q.QueryContext(ctx, deliveryInFlightSQL, conv)
		if err != nil {
			return err
		}
		defer rows.Close()
		if !rows.Next() {
			return errors.Join(rows.Err(), errNoCount)
		}
		return rows.Scan(&n)
	}); err != nil {
		return true
	}
	return n > 0
}

func (w *Watcher) OnIdle(run db.Run) {
	w.d.Tasks.Go(w.d.Lifetime, "composer draft watch", func(ctx context.Context) { w.watch(ctx, run.ID) })
}

func (w *Watcher) watch(ctx context.Context, runID ports.RunID) {
	var waited time.Duration
	empties := 0
	for _, at := range probes {
		if err := w.d.Clock.Sleep(ctx, at-waited); err != nil {
			return
		}
		waited = at
		var run *db.Run
		if err := w.d.Store.Read(func(q db.CoreConn) (err error) {
			run, err = db.Fetch[db.Run](ctx, q, runID)
			return err
		}); err != nil || run == nil {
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
		present, known := w.probe(ctx, *run)
		switch {
		case !known:
		case present:
			if w.markAnnounced(runID) {
				w.announce(ctx, *run, true)
			}
			return
		default:
			if w.forget(runID) {
				w.announce(ctx, *run, false)
				return
			}
			if empties++; empties >= 2 {
				return
			}
		}
	}
}

func (w *Watcher) OnNotIdle(run db.Run) {
	if !w.forget(run.ID) {
		return
	}
	w.d.Tasks.Go(w.d.Lifetime, "composer draft gone", func(ctx context.Context) { w.announce(ctx, run, false) })
}

func (w *Watcher) markAnnounced(run ports.RunID) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	if _, ok := w.announced[run]; ok {
		return false
	}
	if len(w.announced) >= announcedMax {
		clear(w.announced)
	}
	w.announced[run] = struct{}{}
	return true
}

func (w *Watcher) forget(run ports.RunID) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	_, ok := w.announced[run]
	delete(w.announced, run)
	return ok
}
