package dangerousrm

import (
	"context"
	"strings"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/kinds"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

const (
	Settle    = 700 * time.Millisecond
	readLines = 80
)

type WatchDeps struct {
	Panes ports.RunPaneReader
	Tasks ports.BgTasks
	Clock ports.Clock
	First func(ctx context.Context, run db.Run)
}

type Watcher struct {
	ctx context.Context
	s   *Service
	d   WatchDeps
}

func NewWatcher(ctx context.Context, s *Service, d WatchDeps) (*Watcher, error) {
	if s == nil || d.Panes == nil || d.Tasks == nil || d.Clock == nil {
		return nil, ErrMissingDeps
	}
	return &Watcher{ctx: ctx, s: s, d: d}, nil
}

func (w *Watcher) OnBlocked(run db.Run) {
	w.d.Tasks.Go(w.ctx, "dangerous rm observe", func(ctx context.Context) {
		if w.d.Clock.Sleep(ctx, Settle) == nil {
			w.Observe(ctx, run)
		}
	})
}

func (w *Watcher) isClaude(ctx context.Context, id string) bool {
	var bot *db.Bot
	err := w.s.d.Store.Read(func(q db.CoreConn) (err error) {
		bot, err = db.Fetch[db.Bot](ctx, q, id)
		return err
	})
	return err == nil && bot != nil && kinds.Harness(bot.Kind) == "claude"
}

func (w *Watcher) Observe(ctx context.Context, run db.Run) {
	if !w.isClaude(ctx, run.BotID) || run.PaneID == nil || strings.TrimSpace(*run.PaneID) == "" {
		return
	}
	if w.d.First != nil {
		w.d.First(ctx, run)
	}
	screen, err := w.d.Panes.ReadRunPane(ctx, run.BotID, run.HerdrSession, *run.PaneID, ports.PaneReadVisible, readLines)
	if err != nil || screen == nil {
		return
	}
	w.s.ObserveScreen(ctx, run, *screen)
}
