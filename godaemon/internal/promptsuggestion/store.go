package promptsuggestion

import (
	"context"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/composer"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/kinds"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

var burst = [...]time.Duration{1500 * time.Millisecond, 3500 * time.Millisecond, 7000 * time.Millisecond, 14000 * time.Millisecond}

type Store struct {
	mu sync.Mutex
	m  map[string]string
}

func NewStore() *Store { return &Store{m: map[string]string{}} }

func (s *Store) Of(runID string) (string, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	t, ok := s.m[runID]
	return t, ok
}

func (s *Store) Set(runID string, text *string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if text == nil {
		_, had := s.m[runID]
		delete(s.m, runID)
		return had
	}
	old, had := s.m[runID]
	s.m[runID] = *text
	return !had || old != *text
}

func (s *Store) Forget(runID string) bool { return s.Set(runID, nil) }

func (s *Store) RetainRuns(active []string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	retainRunsIn(s.m, active)
}

func retainRunsIn(m map[string]string, active []string) {
	for id := range m {
		if !slices.Contains(active, id) {
			delete(m, id)
		}
	}
}

func (s *Store) PromptSuggestion(runID string, agentStatus *string) any {
	if agentStatus == nil || *agentStatus != "idle" {
		return nil
	}
	if t, ok := s.Of(runID); ok {
		return t
	}
	return nil
}

type StyledPane interface {
	ReadStyled(ctx context.Context, pane, source string, lines uint32) (string, error)
}

type RunPaneReader interface {
	ReadStyledRunPane(ctx context.Context, bot ports.BotID, runSession *ports.SessionID, paneID string, source ports.PaneReadSource, lines uint32) (*string, error)
}

type StatusEvents interface {
	BotStatusChanged(ctx context.Context, bot ports.BotID) error
}

type Observer struct {
	Store  *Store
	DB     *db.CoreStore
	Reader RunPaneReader
	Events StatusEvents
	Clock  ports.Clock
	Tasks  ports.BgTasks
}

func (o *Observer) emit(ctx context.Context, botID string) {
	if err := o.Events.BotStatusChanged(ctx, ports.BotID(botID)); err != nil {
		slog.Warn("prompt suggestion bot-status projection failed", "bot", botID, "error", err)
	}
}

func (o *Observer) record(ctx context.Context, run db.Run, styled string) bool {
	found, has := composer.PromptSuggestion("claude", styled)
	var text *string
	if has {
		text = &found
	}
	if o.Store.Set(run.ID, text) {
		slog.Info("prompt suggestion changed", "run", run.ID, "bot", run.BotID, "suggestion", has)
		o.emit(ctx, run.BotID)
	}
	return has
}

func (o *Observer) forgetIdle(ctx context.Context, run db.Run) {
	if o.Store.Forget(run.ID) {
		o.emit(ctx, run.BotID)
	}
}

func (o *Observer) isClaude(ctx context.Context, botID string) bool {
	var bot *db.Bot
	err := o.DB.Read(func(q db.CoreConn) error {
		var err error
		bot, err = db.Fetch[db.Bot](ctx, q, botID)
		return err
	})
	return err == nil && bot != nil && kinds.Harness(bot.Kind) == "claude"
}

func (o *Observer) Observe(ctx context.Context, run db.Run) (has bool, ok bool) {
	if run.State != "running" || run.AgentStatus != "idle" {
		o.forgetIdle(ctx, run)
		return false, true
	}
	if !o.isClaude(ctx, run.BotID) {
		return false, true
	}
	if run.PaneID == nil || strings.TrimSpace(*run.PaneID) == "" {
		return false, false
	}
	text, err := o.Reader.ReadStyledRunPane(ctx, ports.BotID(run.BotID), run.HerdrSession, *run.PaneID, ports.PaneReadVisible, 80)
	if err != nil || text == nil {
		return false, false
	}
	return o.record(ctx, run, *text), true
}

func (o *Observer) ObserveSweep(ctx context.Context, run db.Run, plain string, c StyledPane, pane string) {
	if run.State != "running" || run.AgentStatus != "idle" {
		o.forgetIdle(ctx, run)
		return
	}
	if _, typed := composer.ComposerText("claude", plain); !typed {
		o.forgetIdle(ctx, run)
		return
	}
	styled, err := c.ReadStyled(ctx, pane, string(ports.PaneReadVisible), 80)
	if err != nil {
		return
	}
	o.record(ctx, run, styled)
}

func (o *Observer) Forget(runID string) { o.Store.Forget(runID) }

func (o *Observer) OnIdle(run db.Run) {
	runID := run.ID
	o.Tasks.Go(context.Background(), "prompt_suggestion_on_idle", func(ctx context.Context) {
		var waited time.Duration
		for _, at := range burst {
			if o.Clock.Sleep(ctx, at-waited) != nil {
				return
			}
			waited = at
			var cur *db.Run
			if err := o.DB.Read(func(q db.CoreConn) error {
				var err error
				cur, err = db.Fetch[db.Run](ctx, q, runID)
				return err
			}); err != nil || cur == nil {
				return
			}
			has, ok := o.Observe(ctx, *cur)
			if ok && has {
				return
			}
			if cur.State != "running" || cur.AgentStatus != "idle" {
				return
			}
		}
	})
}
