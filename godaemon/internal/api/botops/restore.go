package botops

import (
	"context"
	"errors"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/auth"
	"slices"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/claudechrome"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/projection"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/racepoint"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/runners/reconcile"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/serdejson"
)

const (
	nameTakenSQL    = "SELECT id FROM bots WHERE project_id = ? AND name = ? AND deleted_at IS NULL AND id <> ?"
	restoreChildSQL = `UPDATE bots SET deleted_at = NULL WHERE id = ? AND deleted_at IS NOT NULL
               AND EXISTS (SELECT 1 FROM projects p WHERE p.id = bots.project_id AND p.deleted_at IS NULL)
               AND (bots.parent_bot_id IS NULL OR EXISTS (SELECT 1 FROM bots parent WHERE parent.id = bots.parent_bot_id AND parent.deleted_at IS NULL))`
	abandonRestartSQL = `UPDATE intents SET status='abandoned', last_error='bot restore superseded the pending restart', updated_at=?
         WHERE kind='restart' AND subject_id=? AND status IN ('pending','running')`
	forgetDeletedCfgSQL = "UPDATE bots SET deleted_cfg_json = NULL WHERE id = ?"

	lockAttempts = 3

	pointRestoreChildAfterLiveness racepoint.Point = "restore_child_after_liveness_check"
)

var errProjectGone = errors.New("project-gone")

func restoreBot(ctx context.Context, rt *Runtime, q request) (map[string]any, error) {
	id := q.id
	bot, locks, err := lockForRestore(ctx, rt, id)
	if err != nil {
		return nil, err
	}
	defer locks.Unlock()
	ctx = context.WithoutCancel(ctx)
	if bot.DeletedAt == nil {
		return nil, conflict("bot is not deleted", map[string]any{"bot_id": id})
	}
	if err := rt.RefuseHandedOff(ctx, id); err != nil {
		return nil, err
	}
	if err := rt.RevokeShare(ctx, id); err != nil {
		return nil, up(err)
	}
	taken, err := read(rt, func(c db.CoreConn) ([]string, error) {
		return scanAll[string](ctx, c, nameTakenSQL, bot.ProjectID, bot.Name, id)
	})
	if err != nil {
		return nil, err
	}
	if len(taken) > 0 {
		return nil, conflict("bot name already in use in this project", map[string]any{"bot_id": id, "name": bot.Name, "taken_by": taken[0]})
	}
	committed := false
	if bot.ManagedBy != "user" {
		err = restoreChildRow(ctx, rt, bot)
	} else {
		committed, err = restoreConfigEntry(ctx, rt, bot, q.principal.Kind == auth.User)
	}
	if err != nil && !committed {
		return nil, err
	}
	rt.Files.restore(ctx, rt.Store, id)
	rt.RestoreRemote(ctx, id)
	rt.Emit("bot_changed", map[string]any{"bot_id": id})
	rt.Emit("project_changed", map[string]any{"project_id": bot.ProjectID})
	if err != nil {
		return nil, err
	}
	return map[string]any{"bot_id": id}, nil
}

func equalPtr(a, b *string) bool {
	return (a == nil) == (b == nil) && (a == nil || *a == *b)
}

func lockForRestore(ctx context.Context, rt *Runtime, id string) (*db.Bot, ports.BotLockSet, error) {
	for attempt := 0; attempt < lockAttempts; attempt++ {
		before, err := botRow(ctx, rt, id)
		if err != nil {
			return nil, nil, err
		}
		ids := []string{id}
		if before.ParentBotID != nil && *before.ParentBotID != "" {
			ids = append(ids, *before.ParentBotID)
		}
		locks, err := rt.Locks.LockBotsInOrder(ctx, ids)
		if err != nil {
			return nil, nil, up(err)
		}
		now, err := botRow(ctx, rt, id)
		if err != nil {
			locks.Unlock()
			return nil, nil, err
		}
		if now.ManagedBy == before.ManagedBy && equalPtr(now.ParentBotID, before.ParentBotID) {
			return now, locks, nil
		}
		locks.Unlock()
	}
	return nil, nil, conflict("parent_changed", map[string]any{"bot_id": id})
}

func abandonPendingRestart(ctx context.Context, c db.CoreConn, id string) error {
	_, err := c.ExecContext(ctx, abandonRestartSQL, db.Now(), id)
	return err
}

func restoreChildRow(ctx context.Context, rt *Runtime, bot *db.Bot) error {
	gone := conflict("the project or parent bot of this child is deleted", map[string]any{"bot_id": bot.ID})
	project, err := fetch[db.Project](ctx, rt, bot.ProjectID)
	if err != nil {
		return err
	}
	parentLive := bot.ParentBotID == nil
	if !parentLive {
		parent, err := fetch[db.Bot](ctx, rt, *bot.ParentBotID)
		if err != nil {
			return err
		}
		parentLive = parent != nil && parent.DeletedAt == nil
	}
	if project == nil || project.DeletedAt != nil || !parentLive {
		return gone
	}
	racepoint.Hit(ctx, pointRestoreChildAfterLiveness, bot.ID)
	err = rt.Store.Write(ctx, func(c db.CoreConn) error {
		if _, err := reconcile.RecordRetirementGraceOn(ctx, c, bot.ID); err != nil {
			return err
		}
		res, err := c.ExecContext(ctx, restoreChildSQL, bot.ID)
		if err != nil {
			return err
		}
		changed, err := res.RowsAffected()
		if err != nil {
			return err
		}
		if changed != 1 {
			return gone
		}
		return abandonPendingRestart(ctx, c, bot.ID)
	})
	var lc *ports.LcError
	switch {
	case err == nil:
		return nil
	case errors.As(err, &lc):
		return lc
	}
	return up(err)
}

func restoreConfigEntry(ctx context.Context, rt *Runtime, bot *db.Bot, byUser bool) (bool, error) {
	entry, err := rebuildEntry(bot)
	if err != nil {
		return false, err
	}
	if !byUser {
		entry.Args = claudechrome.Strip(entry.Args)
	}
	err = rt.Config.UpdateAndProject(ctx, func(cfg *config.Config) error {
		p := projectEntry(cfg, bot.ProjectID)
		if p == nil {
			return errProjectGone
		}
		if botIndex(p, bot.ID) < 0 {
			p.Bots = append(slices.Clip(p.Bots), entry)
		}
		return nil
	})
	if errors.Is(err, errProjectGone) {
		return false, conflict("the project of this bot is deleted", map[string]any{"bot_id": bot.ID, "project_id": bot.ProjectID})
	}
	if err != nil {
		return false, projection.Err(err)
	}
	for _, step := range []func(db.CoreConn) error{
		func(c db.CoreConn) error { return abandonPendingRestart(ctx, c, bot.ID) },
		func(c db.CoreConn) error {
			_, err := c.ExecContext(ctx, forgetDeletedCfgSQL, bot.ID)
			return err
		},
	} {
		if err := rt.Store.Write(ctx, step); err != nil {
			return true, up(err)
		}
	}
	return true, nil
}

type savedEntry struct {
	Name              string            `json:"name"`
	Kind              string            `json:"kind"`
	Role              *string           `json:"role"`
	Track             *string           `json:"track"`
	RuntimeOverride   *map[string]any   `json:"runtime_override"`
	ManagerUse        bool              `json:"manager_use" serde:"default"`
	Model             *string           `json:"model"`
	Effort            *string           `json:"effort"`
	Fast              bool              `json:"fast" serde:"default"`
	Persona           *string           `json:"persona"`
	Args              []string          `json:"args" serde:"default"`
	Autostart         bool              `json:"autostart" serde:"default"`
	InjectHooks       bool              `json:"inject_hooks" serde:"default"`
	AutoApprove       bool              `json:"auto_approve" serde:"default"`
	Identity          *string           `json:"identity"`
	Env               map[string]string `json:"env" serde:"default"`
	HerdrSession      *string           `json:"herdr_session"`
	WebSearch         bool              `json:"web_search" serde:"default"`
	WebFetch          bool              `json:"web_fetch" serde:"default"`
	ID                *string           `json:"id"`
	CreateRequestID   *string           `json:"create_request_id"`
	CreateFingerprint *string           `json:"create_fingerprint"`
	ForkFrom          *string           `json:"fork_from"`
}

func tomlMap(v map[string]any) *map[string]any {
	out, _ := config.JSONValue(v).(map[string]any)
	return &out
}

func rebuildEntry(bot *db.Bot) (config.BotCfg, error) {
	id := bot.ID
	if bot.DeletedCfgJSON != nil {
		saved := savedEntry{ManagerUse: true, InjectHooks: true, AutoApprove: true}
		if serdejson.UnmarshalString(*bot.DeletedCfgJSON, &saved) == nil {
			out := config.BotCfg{
				ID: &id, Name: bot.Name, Kind: saved.Kind, Role: saved.Role, Track: saved.Track, ManagerUse: saved.ManagerUse,
				Model: saved.Model, Effort: saved.Effort, Fast: saved.Fast, Persona: saved.Persona,
				Args: saved.Args, Autostart: saved.Autostart, InjectHooks: saved.InjectHooks, AutoApprove: saved.AutoApprove,
				Identity: saved.Identity, Env: saved.Env, HerdrSession: saved.HerdrSession, WebSearch: saved.WebSearch, WebFetch: saved.WebFetch,
			}
			if saved.RuntimeOverride != nil {
				out.RuntimeOverride = tomlMap(*saved.RuntimeOverride)
			}
			return out, nil
		}
	}
	var args []string
	if err := serdejson.UnmarshalString(bot.ArgsJSON, &args); err != nil {
		return config.BotCfg{}, conflict("bot args_json is unreadable; not restoring", map[string]any{"bot_id": id, "error": err.Error()})
	}
	var env map[string]string
	if err := serdejson.UnmarshalString(bot.EnvJSON, &env); err != nil {
		return config.BotCfg{}, conflict("bot env_json is unreadable; not restoring", map[string]any{"bot_id": id, "error": err.Error()})
	}
	out := config.BotCfg{
		ID: &id, Name: bot.Name, Kind: bot.Kind, Role: bot.Role, Track: bot.Track, ManagerUse: bot.ManagerUse != 0,
		Model: bot.Model, Effort: bot.Effort, Fast: bot.Fast != 0, Persona: bot.Persona, Args: args, Autostart: bot.Autostart != 0,
		InjectHooks: bot.InjectHooks != 0, AutoApprove: bot.AutoApprove != 0, Identity: bot.Identity, Env: env, HerdrSession: bot.HerdrSession,
	}
	if bot.RuntimeOverrideJSON != nil {
		var override map[string]any
		if serdejson.UnmarshalString(*bot.RuntimeOverrideJSON, &override) == nil {
			out.RuntimeOverride = tomlMap(override)
		}
	}
	return out, nil
}
