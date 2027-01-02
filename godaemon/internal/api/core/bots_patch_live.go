package core

import (
	"context"
	"fmt"
	"slices"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/kinds"
)

func liveFields(kind string, b *botPatch) []string {
	in := b.in
	extras := func(skip ...string) bool {
		hit := func(name string, present bool) bool { return present && !slices.Contains(skip, name) }
		return hit("model", b.model != nil) || hit("effort", b.effortIn != nil) || hit("fast", in.Fast != nil) ||
			b.persona != nil || in.Args != nil || b.identity != nil || b.env != nil || b.chrome != nil || in.AutoApprove != nil || in.InjectHooks != nil
	}
	switch kinds.Harness(kind) {
	case "codex":
		if extras("model", "effort", "fast") {
			return []string{}
		}
		out := []string{}
		if b.model != nil {
			out = append(out, "model")
		}
		if b.effortIn != nil {
			out = append(out, "effort")
		}
		if in.Fast != nil {
			out = append(out, "fast")
		}
		return out
	case "grok":
		if b.model != nil && !extras("model", "effort") {
			return []string{"model"}
		}
		if b.effortIn != nil && !extras("effort") {
			return []string{"effort"}
		}
	case kinds.MuseClaude:
		if b.effortIn != nil && !extras("effort") {
			return []string{"effort"}
		}
	case "claude", "agy":
		if b.model != nil && !extras("model") {
			return []string{"model"}
		}
		if b.effortIn != nil && !extras("effort") {
			return []string{"effort"}
		}
	}
	return []string{}
}

type liveModelHolder interface {
	HoldsLiveModel(ctx context.Context, botID string) bool
}

func botAndRun(ctx context.Context, s *db.CoreStore, id string) (*db.Bot, *db.Run, error) {
	bot, err := botByID(ctx, s, id)
	if err != nil {
		return nil, nil, err
	}
	run, err := activeRun(ctx, s, id)
	return bot, run, err
}

func (rt *Runtime) staleOrUnknown(ctx context.Context, id string) bool {
	bot, run, err := botAndRun(ctx, rt.Store, id)
	if err != nil || bot == nil || run == nil {
		return true
	}
	return rt.Patching.LaunchRevStale(*bot, *run)
}

func finishPatch(ctx context.Context, rt *Runtime, id, kind string, b *botPatch, needsRestart bool, prePatchRev *string) (map[string]any, error) {
	fields := liveFields(kind, b)
	if h, ok := rt.Patching.(liveModelHolder); ok && slices.Contains(fields, "model") && h.HoldsLiveModel(ctx, id) {
		fields = slices.DeleteFunc(fields, func(f string) bool { return f == "model" })
		needsRestart = needsRestart && len(fields) > 0
	}
	var live *LiveOutcome
	interrupted := false
	var baseline, target string
	if needsRestart && len(fields) > 0 {
		bot, err := botByID(ctx, rt.Store, id)
		if err != nil {
			out := map[string]any{"needs_restart": true}
			if b.remapped != nil {
				out["remapped"] = b.remapped
			}
			out["live_apply"] = map[string]any{"fields": fields, "applied": false, "deferred": false, "interrupted": false,
				"pending_bookkeeping": false, "reason": fmt.Sprintf("target_revision_unreadable: %v", err)}
			return out, nil
		}
		if bot != nil {
			target = rt.Patching.LaunchRev(*bot)
		}
		baseline = target
		if prePatchRev != nil {
			baseline = *prePatchRev
		}
		outcome, intr := rt.Patching.ApplyLiveInterrupting(ctx, id, fields, baseline, target)
		live, interrupted = &outcome, intr
	}
	deferred := live != nil && live.Kind == LiveFailed && rt.Patching.IsBusyReason(live.Reason) &&
		rt.Patching.DeferLive(id, fields, baseline, target, kind != "codex")
	if deferred {
		emitBotChanged(ctx, rt, id)
	}
	switch {
	case live != nil && live.Kind == LiveApplied:
		needsRestart = rt.staleOrUnknown(ctx, id)
	case live != nil:
		needsRestart = !deferred
	case needsRestart:
		needsRestart = rt.staleOrUnknown(ctx, id)
	}
	roleNeedsRestart := false
	if b.role != nil {
		bot, run, err := botAndRun(ctx, rt.Store, id)
		switch {
		case err != nil:
			roleNeedsRestart = true
		case run == nil:
		case bot == nil:
			roleNeedsRestart = true
		default:
			project, err := projectByID(ctx, rt.Store, bot.ProjectID)
			if err != nil || project == nil {
				roleNeedsRestart = true
			} else {
				want := fmt.Sprintf("%s:%s:%s:%s", project.ID, project.Host, project.Mode, strOr(bot.Role))
				roleNeedsRestart = run.RuntimeRolePolicy == nil || *run.RuntimeRolePolicy != want
			}
		}
	}
	out := map[string]any{"needs_restart": !kinds.IsAPI(kind) && (needsRestart || roleNeedsRestart)}
	if b.remapped != nil {
		out["remapped"] = b.remapped
	}
	if kind == kinds.ClaudeAPI && b.model != nil {
		if v, found, err := queryOne(ctx, rt.Store, apiBotSessionSQL, id); err == nil && found && v.String == "1" {
			out["message"] = "下一回合起用新模型接續同一段對話"
		}
	}
	if live != nil {
		var reason any
		if live.Kind != LiveApplied {
			reason = live.Reason
		}
		out["live_apply"] = map[string]any{"fields": fields, "applied": live.Kind == LiveApplied, "deferred": deferred,
			"interrupted": interrupted, "pending_bookkeeping": live.Kind == LiveBookkeepingPending, "reason": reason}
	}
	return out, nil
}
