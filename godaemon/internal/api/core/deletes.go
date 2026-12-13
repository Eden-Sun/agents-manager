package core

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/api/axumjson"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/auth"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/configcheck"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/intents"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/racepoint"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisor/store"
)

func init() {
	write(http.MethodDelete, "/api/bots/{id}", deleteBotRoute)
	write(http.MethodDelete, "/api/projects/{id}", deleteProjectRoute)
}

const (
	lastManagerSQL = `SELECT b.project_id FROM bots b JOIN projects p ON p.id = b.project_id
         WHERE b.id = ? AND b.deleted_at IS NULL AND b.parent_bot_id IS NULL AND b.role = 'manager' AND p.mode = 'expert'
           AND (SELECT COUNT(*) FROM bots o WHERE o.project_id = b.project_id AND o.role = 'manager' AND o.parent_bot_id IS NULL AND o.deleted_at IS NULL) <= 1`
	softDeleteChildSQL   = "UPDATE bots SET deleted_at=? WHERE id=? AND deleted_at IS NULL"
	deleteChildBotSQL    = "UPDATE bots SET deleted_at = ? WHERE id = ?"
	keepDeletedCfgSQL    = "UPDATE bots SET deleted_cfg_json = ? WHERE id = ?"
	botHandedOffToSQL    = "SELECT p.handed_off_to FROM bots b JOIN projects p ON p.id = b.project_id WHERE b.id = ?"
	affectedSchedulesSQL = "SELECT id, name FROM schedules WHERE bot_id = ? AND deleted_at IS NULL ORDER BY id"
)

func httpCaller(r *http.Request) string {
	return configcheck.HTTPCaller(r.Context())
}

func deleteReady(rt *Runtime) error {
	if rt.Store == nil || rt.Emit == nil || rt.Config == nil || rt.Locks == nil || rt.Guards == nil || rt.Intents == nil || rt.Lifecycle == nil || rt.Cleanup == nil {
		return notWired("delete")
	}
	return nil
}

func deleteBotRoute(ctx context.Context, rt *Runtime, r *http.Request) (map[string]any, error) {
	var confirm *string
	if err := queryParams(r, axumjson.Option("confirm", &confirm)); err != nil {
		return nil, err
	}
	if err := deleteReady(rt); err != nil {
		return nil, err
	}
	id := r.PathValue("id")
	p := principalOf(ctx)
	if p.Kind == auth.Bot {
		if err := refuseLastManager(ctx, rt.Store, id); err != nil {
			return nil, err
		}
	}
	if err := requireConfirmPrincipal(ctx, rt, p, confirm); err != nil {
		return nil, err
	}
	if err := rt.Guards.GuardBotDelete(ctx, id, confirm); err != nil {
		return nil, err
	}
	return deleteBot(ctx, rt, id, httpCaller(r))
}

func deleteProjectRoute(ctx context.Context, rt *Runtime, r *http.Request) (map[string]any, error) {
	var confirm *string
	if err := queryParams(r, axumjson.Option("confirm", &confirm)); err != nil {
		return nil, err
	}
	if err := deleteReady(rt); err != nil {
		return nil, err
	}
	id := r.PathValue("id")
	if err := requireConfirmPrincipal(ctx, rt, principalOf(ctx), confirm); err != nil {
		return nil, err
	}
	if err := rt.Guards.GuardProjectDelete(ctx, id, confirm); err != nil {
		return nil, err
	}
	return deleteProject(ctx, rt, id, httpCaller(r))
}

func refuseLastManager(ctx context.Context, s *db.CoreStore, id string) error {
	projectID, found, err := queryOne(ctx, s, lastManagerSQL, id)
	if err != nil {
		return up(err)
	}
	if !found {
		return nil
	}
	return conflict("last_manager", map[string]any{"bot_id": id, "project_id": projectID.String})
}

func requireConfirmPrincipal(ctx context.Context, rt *Runtime, p auth.Principal, confirm *string) error {
	if confirm == nil {
		return nil
	}
	denied := forbidden("confirm_not_allowed")
	switch p.Kind {
	case auth.Unauthenticated, auth.User, auth.Service:
		return nil
	case auth.Child:
		return denied
	case auth.Bot:
		role, err := store.RoleOfBot(ctx, rt.Store, p.BotID)
		if err != nil {
			return upMsg(err.Error())
		}
		if role == nil {
			return denied
		}
		return nil
	}
	return denied
}

func refuseHandoff(ctx context.Context, s *db.CoreStore, botID string) error {
	host, _, err := queryOne(ctx, s, botHandedOffToSQL, botID)
	if err == nil && !host.Valid {
		return nil
	}
	if err != nil {
		return upMsg(fmt.Sprintf("cannot tell whether bot `%s` was handed off: %v", botID, err))
	}
	return conflict("handed_off", map[string]any{"bot_id": botID, "handed_off_to": host.String,
		"message": fmt.Sprintf("這個專案已移交給 %s 的 daemon 管理，這裡不替它開、關、送 prompt 或操作 pane；要收回請先清掉專案的「已移交」。", host.String)})
}

func queryOne(ctx context.Context, s *db.CoreStore, stmt string, args ...any) (sql.NullString, bool, error) {
	var v sql.NullString
	found := false
	err := s.Read(func(q db.CoreConn) error {
		rows, err := q.QueryContext(ctx, stmt, args...)
		if err != nil {
			return err
		}
		defer rows.Close()
		if rows.Next() {
			found = true
			if err := rows.Scan(db.StrictDests(&v)...); err != nil {
				return err
			}
		}
		return rows.Err()
	})
	return v, found, err
}

func liveBots(ctx context.Context, s *db.CoreStore) ([]db.Bot, error) {
	var out []db.Bot
	err := s.Read(func(q db.CoreConn) error {
		var err error
		out, err = db.LiveBots(ctx, q)
		return err
	})
	return out, err
}

func botByID(ctx context.Context, s *db.CoreStore, id string) (*db.Bot, error) {
	var b *db.Bot
	err := s.Read(func(q db.CoreConn) error {
		var err error
		b, err = db.Fetch[db.Bot](ctx, q, id)
		return err
	})
	return b, err
}

func activeRun(ctx context.Context, s *db.CoreStore, botID string) (*db.Run, error) {
	var run *db.Run
	err := s.Read(func(q db.CoreConn) error {
		var err error
		run, err = db.ActiveRun(ctx, q, botID)
		return err
	})
	return run, err
}

func botHost(ctx context.Context, s *db.CoreStore, botID string) (string, error) {
	var h string
	err := s.Read(func(q db.CoreConn) error {
		var err error
		h, err = db.BotHost(ctx, q, botID)
		return err
	})
	return h, err
}

func execSQL(ctx context.Context, s *db.CoreStore, stmt string, args ...any) error {
	return s.Write(ctx, func(q db.CoreConn) error {
		_, err := q.ExecContext(ctx, stmt, args...)
		return err
	})
}

func descendantChildren(ctx context.Context, s *db.CoreStore, root string) ([]db.Bot, error) {
	all, err := liveBots(ctx, s)
	if err != nil {
		return nil, err
	}
	var out []db.Bot
	frontier := []string{root}
	for len(frontier) > 0 {
		pid := frontier[len(frontier)-1]
		frontier = frontier[:len(frontier)-1]
		for _, b := range all {
			if b.ManagedBy != "child" || b.ParentBotID == nil || *b.ParentBotID != pid {
				continue
			}
			if slices.ContainsFunc(out, func(x db.Bot) bool { return x.ID == b.ID }) {
				continue
			}
			frontier = append(frontier, b.ID)
			out = append(out, b)
		}
	}
	return out, nil
}

func botIDs(bots []db.Bot) []string {
	ids := make([]string, len(bots))
	for i, b := range bots {
		ids[i] = b.ID
	}
	return ids
}

const (
	pointDeleteAfterIntent        racepoint.Point = "delete_after_intent"
	pointDeleteBotAfterDecided    racepoint.Point = "delete_bot_after_decided"
	pointDeleteProjectBeforeLock  racepoint.Point = "delete_project_before_lock"
	pointDeleteProjectAfterCommit racepoint.Point = "delete_project_after_commit"
	pointDetachDone               racepoint.Point = "detach_done"
)

func writeChildDelete(ctx context.Context, store *db.CoreStore, stmt, botID string) error {
	return store.Write(ctx, func(q db.CoreConn) error {
		if _, err := q.ExecContext(ctx, stmt, db.Now(), botID); err != nil {
			return err
		}
		return intents.CancelPromoteForDeleteOn(ctx, q, botID)
	})
}

func softDeleteChild(ctx context.Context, rt *Runtime, botID string) error {
	if err := writeChildDelete(ctx, rt.Store, softDeleteChildSQL, botID); err != nil {
		return err
	}
	rt.Cleanup.ScheduleRetentionAfterDelete()
	return rt.Cleanup.RevokeBotShare(ctx, botID)
}

func stopForDeleteLocked(ctx context.Context, rt *Runtime, guard ports.BotLockGuard) error {
	botID := guard.BotID()
	forced := false
	if err := rt.Lifecycle.StopBotLocked(ctx, guard); err != nil {
		slog.Warn("could not stop the bot while deleting it; ending its run", "bot", botID, "error", err)
		if run, err := activeRun(ctx, rt.Store, botID); err == nil && run != nil {
			rt.Lifecycle.MarkRunExited(ctx, run.ID, "the bot was deleted while its host was unreachable")
			forced = true
		}
	}
	run, err := activeRun(ctx, rt.Store, botID)
	switch {
	case err != nil:
		slog.Warn("could not confirm the bot has no live run; keeping its directory", "bot", botID, "error", err)
		return errors.New("run_state_unreadable")
	case run != nil:
		slog.Warn("the bot's run is still active after the stop; keeping its directory", "bot", botID, "run", run.ID)
		return errors.New("run_still_active")
	case forced:
		slog.Warn("the stop was not confirmed (the run was ended anyway); keeping the bot's directory", "bot", botID)
		return errors.New("stop_not_confirmed")
	}
	return nil
}

func deleteBot(ctx context.Context, rt *Runtime, id, requestedBy string) (map[string]any, error) {
	var children []db.Bot
	var locks ports.BotLockSet
	for attempt := 0; ; {
		before, err := descendantChildren(ctx, rt.Store, id)
		if err != nil {
			return nil, up(err)
		}
		set, err := rt.Locks.LockBotsInOrder(ctx, append([]string{id}, botIDs(before)...))
		if err != nil {
			return nil, up(err)
		}
		now, err := descendantChildren(ctx, rt.Store, id)
		if err != nil {
			set.Unlock()
			return nil, up(err)
		}
		if slices.Equal(botIDs(now), botIDs(before)) {
			children, locks = now, set
			break
		}
		set.Unlock()
		attempt++
		if attempt >= 3 {
			return nil, conflict("children_changed", map[string]any{"bot_id": id})
		}
	}
	slices.Reverse(children)
	release := true
	defer func() {
		if release {
			locks.Unlock()
		}
	}()
	bot, err := botByID(ctx, rt.Store, id)
	if err != nil {
		return nil, up(err)
	}
	if bot == nil {
		return nil, notFound("bot")
	}
	if err := refuseHandoff(ctx, rt.Store, id); err != nil {
		return nil, err
	}
	if bot.DeletedAt != nil {
		return nil, notFound("bot")
	}
	host, err := botHost(ctx, rt.Store, id)
	if err != nil {
		return nil, up(err)
	}
	for _, b := range append([]db.Bot{*bot}, children...) {
		if _, err := activeRun(ctx, rt.Store, b.ID); err != nil {
			return nil, up(err)
		}
	}
	snapshot := make([]any, len(children))
	for i, c := range children {
		snapshot[i] = map[string]any{"id": c.ID, "managed_by": c.ManagedBy}
	}
	slog.Warn("bot delete requested", "bot", bot.Name, "bot_id", id, "http", requestedBy)
	release = false
	return detach(ctx, rt.Tasks, id, func(bg context.Context) (map[string]any, error) {
		defer locks.Unlock()
		return finishBotDelete(bg, rt, *bot, host, children, snapshot, requestedBy, locks)
	})
}

func finishBotDelete(ctx context.Context, rt *Runtime, bot db.Bot, host string, children []db.Bot, snapshot []any, requestedBy string, locks ports.BotLockSet) (map[string]any, error) {
	id := bot.ID
	intent, err := rt.Intents.Begin(ctx, "delete_bot", id, host, map[string]any{"bots": snapshot, "requested_by": intentRequester(requestedBy)})
	if err != nil {
		return nil, err
	}
	racepoint.Hit(ctx, pointDeleteAfterIntent, id)
	var decided error
	if bot.ManagedBy == "child" {
		if err := writeChildDelete(ctx, rt.Store, deleteChildBotSQL, id); err != nil {
			decided = up(err)
		}
	} else {
		cfgJSON := rt.Config.BotEntryJSON(ctx, bot.ProjectID, id)
		if err := rt.Config.DeleteBot(ctx, id); err != nil {
			decided = deleteErr(err)
		} else if err := execSQL(ctx, rt.Store, keepDeletedCfgSQL, cfgJSON, id); err != nil {
			slog.Warn("could not keep the deleted bot's config entry; restore falls back to the DB columns", "bot", id, "error", err)
		}
	}
	if decided != nil {
		rt.Intents.Abandon(ctx, intent, "the delete was refused")
		return nil, decided
	}
	rt.Cleanup.ScheduleRetentionAfterDelete()
	rt.Cleanup.SweepSchedules(&id)
	racepoint.Hit(ctx, pointDeleteBotAfterDecided, id)
	keys := []string{"bot:" + id}
	for _, c := range children {
		keys = append(keys, "bot:"+c.ID)
	}
	rt.Cleanup.ClearDrafts(ctx, keys)
	childRetry := false
	if err := rt.Cleanup.RevokeBotShare(ctx, id); err != nil {
		slog.Error("bot deleted but its share capability could not be revoked; retrying in the background", "bot", bot.Name, "error", err)
		childRetry = true
	}
	removed := []string{}
	var kept []any
	for _, child := range children {
		g, _ := locks.Guard(child.ID)
		settled := stopForDeleteLocked(ctx, rt, g)
		if err := softDeleteChild(ctx, rt, child.ID); err != nil {
			slog.Error("child could not be soft-deleted; the delete intent stays open and retries in the background", "bot", child.Name, "error", err)
			childRetry = true
			settled = errors.New("soft delete failed; retrying in the background")
		}
		if settled == nil {
			childHost, err := botHost(ctx, rt.Store, child.ID)
			if err != nil {
				childHost = host
			}
			rt.Lifecycle.PurgeBotDir(ctx, child.ID, childHost)
		} else {
			kept = append(kept, map[string]any{"bot_id": child.ID, "reason": settled.Error()})
		}
		rt.Emit("bot_changed", map[string]any{"bot_id": child.ID})
		removed = append(removed, child.ID)
	}
	g, _ := locks.Guard(id)
	if why := stopForDeleteLocked(ctx, rt, g); why == nil {
		rt.Lifecycle.PurgeBotDir(ctx, id, host)
	} else {
		kept = append(kept, map[string]any{"bot_id": id, "reason": why.Error()})
	}
	rt.Emit("bot_changed", map[string]any{"bot_id": id})
	if bot.ManagedBy == "child" {
		rt.Emit("project_changed", map[string]any{"project_id": bot.ProjectID})
	}
	if childRetry {
		rt.Intents.SpawnRetry(intent, "some bot cleanup could not be completed")
	} else {
		rt.Intents.Complete(ctx, intent)
	}
	var schedules any
	rows, err := affectedSchedules(ctx, rt.Store, id)
	if err != nil {
		slog.Warn("deleted bot schedules could not be listed", "error", err)
	} else {
		list := make([]any, 0, len(rows))
		for _, row := range rows {
			rt.Emit("schedules_changed", map[string]any{"project_id": bot.ProjectID, "id": row[0]})
			list = append(list, map[string]any{"id": row[0], "name": row[1]})
		}
		schedules = list
	}
	out := map[string]any{"removed_children": removed, "affected_schedules": schedules}
	if len(kept) > 0 {
		out["kept_dirs"] = kept
	}
	return out, nil
}

func affectedSchedules(ctx context.Context, s *db.CoreStore, botID string) ([][2]string, error) {
	var out [][2]string
	err := s.Read(func(q db.CoreConn) error {
		rows, err := q.QueryContext(ctx, affectedSchedulesSQL, botID)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var row [2]string
			if err := rows.Scan(db.StrictDests(&row[0], &row[1])...); err != nil {
				return err
			}
			out = append(out, row)
		}
		return rows.Err()
	})
	return out, err
}
