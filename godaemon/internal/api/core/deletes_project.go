package core

import (
	"context"
	"log/slog"
	"slices"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/racepoint"
)

func liveProject(ctx context.Context, rt *Runtime, id string) (*db.Project, error) {
	p, err := projectByID(ctx, rt.Store, id)
	if err != nil {
		return nil, up(err)
	}
	if p == nil || p.DeletedAt != nil {
		return nil, notFound("project")
	}
	if p.HandedOffTo != nil {
		return nil, conflict("handed_off", map[string]any{"project_id": id, "handed_off_to": *p.HandedOffTo})
	}
	return p, nil
}

func botsOfProject(ctx context.Context, s *db.CoreStore, id string) ([]db.Bot, error) {
	all, err := liveBots(ctx, s)
	if err != nil {
		return nil, err
	}
	var out []db.Bot
	for _, b := range all {
		if b.ProjectID == id {
			out = append(out, b)
		}
	}
	return out, nil
}

func deleteProject(ctx context.Context, rt *Runtime, id, requestedBy string) (map[string]any, error) {
	if _, err := liveProject(ctx, rt, id); err != nil {
		return nil, err
	}
	var inProject []db.Bot
	var locks ports.BotLockSet
	for attempt := 0; ; {
		bots, err := botsOfProject(ctx, rt.Store, id)
		if err != nil {
			return nil, up(err)
		}
		racepoint.Hit(ctx, pointDeleteProjectBeforeLock, id)
		set, err := rt.Locks.LockBotsInOrder(ctx, botIDs(bots))
		if err != nil {
			return nil, up(err)
		}
		now, err := botsOfProject(ctx, rt.Store, id)
		if err != nil {
			set.Unlock()
			return nil, up(err)
		}
		nowIDs := ports.SortedBotIDs(botIDs(now))
		if slices.Equal(nowIDs, set.BotIDs()) {
			inProject, locks = bots, set
			break
		}
		set.Unlock()
		attempt++
		if attempt >= 3 {
			return nil, conflict("children_changed", map[string]any{"project_id": id})
		}
	}
	release := true
	defer func() {
		if release {
			locks.Unlock()
		}
	}()
	ids := locks.BotIDs()
	for _, botID := range ids {
		run, err := activeRun(ctx, rt.Store, botID)
		if err != nil {
			return nil, up(err)
		}
		if run != nil {
			return nil, conflict("all bots must be stopped first", map[string]any{"bot_id": botID})
		}
	}
	project, err := liveProject(ctx, rt, id)
	if err != nil {
		return nil, err
	}
	held := map[string]bool{}
	for _, b := range ids {
		held[b] = true
	}
	snapshot := make([]any, len(inProject))
	for i, b := range inProject {
		snapshot[i] = map[string]any{"id": b.ID, "managed_by": b.ManagedBy}
	}
	slog.Warn("project delete requested", "project_id", id, "http", requestedBy)
	release = false
	return detach(ctx, rt.Tasks, id, func(bg context.Context) (map[string]any, error) {
		defer locks.Unlock()
		return finishProjectDelete(bg, rt, id, project.Host, held, inProject, snapshot, requestedBy, locks)
	})
}

func finishProjectDelete(ctx context.Context, rt *Runtime, id, host string, held map[string]bool, inProject []db.Bot, snapshot []any, requestedBy string, locks ports.BotLockSet) (map[string]any, error) {
	if rt.ExpertGate == nil {
		return nil, notWired("expert_gate")
	}
	gate := rt.ExpertGate(host)
	gate.Lock()
	defer gate.Unlock()
	intent, err := rt.Intents.Begin(ctx, "delete_project", id, host, map[string]any{"bots": snapshot, "requested_by": intentRequester(requestedBy)})
	if err != nil {
		return nil, err
	}
	racepoint.Hit(ctx, pointDeleteAfterIntent, id)
	if err := rt.Config.DeleteProject(ctx, id, held); err != nil {
		rt.Intents.Abandon(ctx, intent, "delete_in_config refused")
		return nil, deleteErr(err)
	}
	rt.Cleanup.ScheduleRetentionAfterDelete()
	shareRetry := false
	if err := rt.Cleanup.RevokeProjectShares(ctx, id); err != nil {
		slog.Error("project deleted but its share links could not all be revoked; retrying in the background", "project", id, "error", err)
		shareRetry = true
	}
	racepoint.Hit(ctx, pointDeleteProjectAfterCommit, id)
	keys := []string{"group:" + id}
	for _, b := range ports.SortedBotIDs(mapKeys(held)) {
		keys = append(keys, "bot:"+b)
	}
	rt.Cleanup.ClearDrafts(ctx, keys)
	var failed []db.Bot
	var kept []any
	var late []db.Bot
	if all, err := liveBots(ctx, rt.Store); err != nil {
		slog.Error("project deleted but its children could not be listed again; stragglers may stay", "project", id, "error", err)
	} else {
		for _, b := range all {
			if b.ProjectID == id && b.ManagedBy != "user" && !held[b.ID] {
				late = append(late, b)
			}
		}
	}
	lateWithRun := map[string]bool{}
	for _, b := range late {
		if run, err := activeRun(ctx, rt.Store, b.ID); err == nil && run == nil {
			continue
		}
		kept = append(kept, map[string]any{"bot_id": b.ID, "reason": "run_still_active"})
		lateWithRun[b.ID] = true
	}
	for _, b := range append(slices.Clone(inProject), late...) {
		if b.ManagedBy == "user" {
			continue
		}
		if err := softDeleteChild(ctx, rt, b.ID); err != nil {
			slog.Error("project deleted but its child could not be soft-deleted; retrying in the background", "bot", b.Name, "error", err)
			failed = append(failed, b)
			continue
		}
		if !lateWithRun[b.ID] {
			rt.Lifecycle.PurgeBotDir(ctx, b.ID, host)
		}
		slog.Info("project deleted; its child bot went with it", "bot", b.Name, "project", id)
	}
	retryFailed := len(failed) > 0 || shareRetry
	if retryFailed {
		rt.Intents.SpawnRetry(intent, "some project cleanup could not be completed")
	}
	for _, b := range inProject {
		if b.ManagedBy != "user" {
			continue
		}
		cur, err := botByID(ctx, rt.Store, b.ID)
		if err == nil && cur != nil && cur.DeletedAt != nil {
			if !rt.Lifecycle.PurgeBotDir(ctx, b.ID, host) {
				kept = append(kept, map[string]any{"bot_id": b.ID, "reason": "purge_failed"})
			}
			continue
		}
		kept = append(kept, map[string]any{"bot_id": b.ID, "reason": "delete_state_unreadable"})
	}
	locks.Unlock()
	rt.Emit("project_changed", map[string]any{"project_id": id})
	if retryFailed {
		return nil, upMsg("project deleted, but some cleanup could not be completed yet; retrying in the background")
	}
	rt.Intents.Complete(ctx, intent)
	out := map[string]any{}
	if len(kept) > 0 {
		out["kept_dirs"] = kept
	}
	return out, nil
}

func mapKeys(m map[string]bool) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	return out
}
