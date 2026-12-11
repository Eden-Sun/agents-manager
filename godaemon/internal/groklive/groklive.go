package groklive

import (
	"context"
	"log/slog"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/runners/runaux"
)

type Runtime struct {
	Model  *string
	Effort *string
}

func opt(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

func ParseFooter(screen string) (Runtime, bool) {
	frag, ok := runaux.GrokComposerFragment(screen)
	if !ok {
		return Runtime{}, false
	}
	model, effort := runaux.GrokTitleModelEffort(frag)
	if model == "" && effort == "" {
		return Runtime{}, false
	}
	return Runtime{Model: opt(model), Effort: opt(effort)}, true
}

type Deps interface {
	Run(ctx context.Context, runID string) (*db.Run, error)
	Bot(ctx context.Context, botID string) (*db.Bot, error)
	FollowChild(ctx context.Context, botID string, model, effort *string) error
	WriteRuntime(ctx context.Context, runID string, model, effort *string) error
	EmitBotStatus(ctx context.Context, botID string)
}

type SyncDeps interface {
	Deps
	LockBot(ctx context.Context, botID string) (unlock func(), err error)
	ActiveRunID(ctx context.Context, botID string) (string, bool)
	ReadVisible(ctx context.Context, runID, paneID string, lines uint32) (string, bool)
}

func moved(child bool, seen, cur *string) *string {
	if seen == nil || (!child && cur == nil) || (cur != nil && *cur == *seen) {
		return nil
	}
	return seen
}

func CorrectRuntimeFromScreen(ctx context.Context, d Deps, runID, screen string) bool {
	seen, ok := ParseFooter(screen)
	if !ok {
		return false
	}
	run, err := d.Run(ctx, runID)
	if err != nil || run == nil {
		return false
	}
	bot, err := d.Bot(ctx, run.BotID)
	if err != nil || bot == nil {
		return false
	}
	child := bot.ManagedBy == "child"
	model := moved(child, seen.Model, run.RuntimeModel)
	effort := moved(child, seen.Effort, run.RuntimeEffort)
	if model == nil && effort == nil {
		return false
	}
	if child {
		if err := d.FollowChild(ctx, bot.ID, model, effort); err != nil {
			slog.Warn("could not follow the grok switch in the child's settings, retrying next sweep", "run", runID, "bot", bot.Name, "error", err)
			return false
		}
	}
	if err := d.WriteRuntime(ctx, runID, model, effort); err != nil {
		slog.Warn("could not record the grok runtime switch, retrying next sweep", "run", runID, "bot", bot.Name, "error", err)
		return false
	}
	slog.Info("grok runtime corrected from the composer footer", "run", runID, "bot", bot.Name, "child", child)
	d.EmitBotStatus(ctx, bot.ID)
	return true
}

func hintMovesRuntime(ctx context.Context, d Deps, runID, screen string) bool {
	seen, ok := ParseFooter(screen)
	if !ok {
		return false
	}
	run, err := d.Run(ctx, runID)
	if err != nil || run == nil {
		return true
	}
	bot, err := d.Bot(ctx, run.BotID)
	if err != nil || bot == nil {
		return true
	}
	child := bot.ManagedBy == "child"
	return moved(child, seen.Model, run.RuntimeModel) != nil || moved(child, seen.Effort, run.RuntimeEffort) != nil
}

func SyncRuntime(ctx context.Context, d SyncDeps, botID, runID, paneID string, hint *string) {
	if hint != nil && !hintMovesRuntime(ctx, d, runID, *hint) {
		return
	}
	unlock, err := d.LockBot(ctx, botID)
	if err != nil {
		return
	}
	defer unlock()
	if id, ok := d.ActiveRunID(ctx, botID); !ok || id != runID {
		return
	}
	text, ok := d.ReadVisible(ctx, runID, paneID, 60)
	if !ok {
		return
	}
	CorrectRuntimeFromScreen(ctx, d, runID, text)
}
