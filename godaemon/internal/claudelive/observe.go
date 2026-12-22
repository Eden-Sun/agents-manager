package claudelive

import (
	"context"
	"log/slog"
	"sync"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/runners/turboapply"
)

type Baselines struct {
	mu sync.Mutex
	m  map[string]Switch
}

func NewBaselines() *Baselines { return &Baselines{m: map[string]Switch{}} }

func (b *Baselines) StartFresh(runID string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.m[runID] = Switch{}
}

func (b *Baselines) Has(runID string) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	_, ok := b.m[runID]
	return ok
}

func (b *Baselines) IsFresh(runID string) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	s, ok := b.m[runID]
	return ok && s.IsZero()
}

func (b *Baselines) RetainRuns(active []string) {
	keep := map[string]bool{}
	for _, id := range active {
		keep[id] = true
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	for id := range b.m {
		if !keep[id] {
			delete(b.m, id)
		}
	}
}

type ObserveDeps interface {
	LockBot(ctx context.Context, botID string) (unlock func(), err error)
	FreshVisible(ctx context.Context, run db.Run) (string, bool)
	Bot(ctx context.Context, botID string) (*db.Bot, error)
	Run(ctx context.Context, runID string) (*db.Run, error)
	ClearChildEffort(ctx context.Context, botID string) error
	WriteRuntime(ctx context.Context, runID string, model, effort *string) error
	WriteBot(ctx context.Context, botID string, model, effort *string) error
	EmitBotChanged(ctx context.Context, botID string)
	EmitBotStatus(ctx context.Context, botID string)
}

func equal(a, b Switch) bool { return same(a.Model, b.Model) && same(a.Effort, b.Effort) }

func same(a, b *string) bool { return a == nil && b == nil || a != nil && b != nil && *a == *b }

func differs(v, cur *string) *string {
	if v == nil || same(v, cur) {
		return nil
	}
	return v
}

func (b *Baselines) Observe(ctx context.Context, d ObserveDeps, run db.Run, screen string) {
	if Parse(screen).IsZero() {
		return
	}
	unlock, err := d.LockBot(ctx, run.BotID)
	if err != nil {
		return
	}
	defer unlock()
	cur, err := d.Run(ctx, run.ID)
	if err != nil || cur == nil || cur.PaneID == nil || run.PaneID == nil || *cur.PaneID != *run.PaneID {
		return
	}
	text, ok := d.FreshVisible(ctx, *cur)
	if !ok {
		return
	}
	seen := Parse(text)
	if seen.IsZero() {
		return
	}
	bot, err := d.Bot(ctx, run.BotID)
	if err != nil || bot == nil {
		return
	}
	child := bot.ManagedBy == "child"
	if !child {
		b.mu.Lock()
		prev, ok := b.m[run.ID]
		if !ok {
			b.m[run.ID] = seen
			b.mu.Unlock()
			return
		}
		b.mu.Unlock()
		if equal(prev, seen) {
			return
		}
	}
	baseline := seen
	model := differs(seen.Model, cur.RuntimeModel)
	effort := differs(seen.Effort, cur.RuntimeEffort)
	var botModel, botEffort *string
	if child {
		botModel = differs(seen.Model, bot.Model)
		if botModel != nil && turboapply.FromLaunch(*cur, *botModel) {
			botModel = nil
		}
		if seen.Effort != nil && *seen.Effort != CLIDefaultEffort {
			botEffort = differs(seen.Effort, bot.Effort)
		}
	}
	clearBotEffort := child && seen.Effort != nil && *seen.Effort == CLIDefaultEffort &&
		cur.RuntimeEffort != nil && *cur.RuntimeEffort != CLIDefaultEffort
	changed := false
	if clearBotEffort {
		if err := d.ClearChildEffort(ctx, bot.ID); err != nil {
			slog.Warn("could not clear the child's effort after /effort auto, retrying next sweep", "run", run.ID, "bot", bot.Name, "error", err)
			return
		}
		changed = true
	}
	if model != nil || effort != nil {
		if err := d.WriteRuntime(ctx, run.ID, model, effort); err != nil {
			slog.Warn("could not record the claude runtime switch, retrying next sweep", "run", run.ID, "bot", bot.Name, "error", err)
			return
		}
		changed = true
		slog.Info("claude runtime switched in the TUI", "run", run.ID, "bot", bot.Name, "child", child)
	}
	if !child {
		b.mu.Lock()
		b.m[run.ID] = baseline
		b.mu.Unlock()
	}
	if botModel != nil || botEffort != nil {
		if err := d.WriteBot(ctx, bot.ID, botModel, botEffort); err != nil {
			slog.Warn("could not follow the claude runtime switch in bots.model/effort, retrying next sweep", "run", run.ID, "bot", bot.Name, "error", err)
		} else {
			changed = true
			d.EmitBotChanged(ctx, bot.ID)
		}
	}
	if changed {
		d.EmitBotStatus(ctx, bot.ID)
	}
}
