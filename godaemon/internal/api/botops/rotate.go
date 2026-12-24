package botops

import (
	"context"
	"errors"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/auth"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/intents"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/lcaux"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/projection"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/racepoint"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/runners/reconcile"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/runners/relay"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/serdejson"
)

const (
	liveDescendantsSQL = `WITH RECURSIVE descendants(id) AS (
             SELECT id FROM bots WHERE parent_bot_id = ?
             UNION
             SELECT b.id FROM bots b JOIN descendants d ON b.parent_bot_id = d.id
         )
         SELECT DISTINCT d.id FROM descendants d
         JOIN runs r ON r.bot_id = d.id AND r.state IN ('starting','running','stopping')
         ORDER BY d.id`
	inheritedPanesSQL = "SELECT pane_id FROM panes WHERE host=? AND owner_bot_id=? ORDER BY pane_id"
	openRestartSQL    = "SELECT id, payload_json FROM intents WHERE kind='restart' AND subject_id=? AND status IN ('pending','running') LIMIT 1"
	setHookTokenSQL   = "UPDATE bots SET hook_token=? WHERE id=? AND hook_token=? AND deleted_at IS NULL"

	intentUnreadable = "restart intent could not be read after credential commit"

	pointRotationAfterDescendants racepoint.Point = "credential_rotation_after_descendant_query"
	pointRotationCommitted        racepoint.Point = "credential_rotation_committed"
)

func rotateCredential(ctx context.Context, rt *Runtime, q request) (map[string]any, error) {
	if q.principal.Kind != auth.User {
		return nil, forbidden("user_only")
	}
	intent, err := commitRotation(ctx, rt, q.id)
	if err != nil {
		return nil, err
	}
	rt.Emit("bot_changed", map[string]any{"bot_id": q.id})
	if intent == "" {
		return map[string]any{"credential_rotated": true, "restarted": false, "run_id": nil}, nil
	}
	ctx = context.WithoutCancel(ctx)
	racepoint.Hit(ctx, pointRotationCommitted, q.id)
	return restartRotated(ctx, rt, q.id, intent)
}

func commitRotation(ctx context.Context, rt *Runtime, id string) (string, error) {
	if err := rt.Store.Read(func(c db.CoreConn) error {
		_, _, err := rotatableBot(ctx, c, id)
		return err
	}); err != nil {
		return "", lcOrUp(err)
	}
	fence, err := relay.BeginRotationFence(rt.Spawns, id)
	if err != nil {
		return "", fenceConflict(err, id)
	}
	defer fence.Close()
	rt.Spawns.WaitDrain(ctx, id)
	if ctx.Err() != nil {
		return "", conflict("credential_rotation_aborted", map[string]any{"bot_id": id})
	}
	guard, err := rt.Locks.LockBot(ctx, id)
	if err != nil {
		return "", up(err)
	}
	defer guard.Unlock()
	if !rt.Spawns.Rotating(id) {
		return "", fenceConflict(relay.ErrRotationPending, id)
	}
	var intent string
	err = rt.Store.Write(ctx, func(c db.CoreConn) error {
		bot, host, err := rotatableBot(ctx, c, id)
		if err != nil {
			return err
		}
		if intent, err = prepareRotationRestart(ctx, c, bot, host); err != nil {
			return err
		}
		res, err := c.ExecContext(ctx, setHookTokenSQL, projection.NewToken(), id, bot.HookToken)
		if err != nil {
			return err
		}
		changed, err := res.RowsAffected()
		if err != nil {
			return err
		}
		if changed == 0 {
			return notFound("bot")
		}
		return nil
	})
	if err != nil {
		return "", lcOrUp(err)
	}
	return intent, nil
}

func lcOrUp(err error) error {
	var lc *ports.LcError
	if errors.As(err, &lc) {
		return lc
	}
	return up(err)
}

func rotatableBot(ctx context.Context, c db.CoreConn, id string) (*db.Bot, string, error) {
	bot, err := db.Fetch[db.Bot](ctx, c, id)
	if err != nil {
		return nil, "", err
	}
	if bot == nil || bot.DeletedAt != nil {
		return nil, "", notFound("bot")
	}
	if bot.ManagedBy == "child" {
		return nil, "", conflict("child_uses_parent_credential", map[string]any{"bot_id": id, "parent_bot_id": bot.ParentBotID})
	}
	if err := lcaux.RefuseDefaultSession(*bot); err != nil {
		return nil, "", err
	}
	host, err := db.BotHost(ctx, c, id)
	if err != nil {
		return nil, "", err
	}
	if err := refuseInheritors(ctx, c, id, host); err != nil {
		return nil, "", err
	}
	return bot, host, nil
}

func fenceConflict(_ error, id string) error {
	return conflict("credential_rotation_pending", map[string]any{"bot_id": id})
}

func refuseInheritors(ctx context.Context, c db.CoreConn, id, host string) error {
	children, err := scanAll[string](ctx, c, liveDescendantsSQL, id)
	if err != nil {
		return err
	}
	racepoint.Hit(ctx, pointRotationAfterDescendants, id)
	if len(children) > 0 {
		return conflict("live_children_use_credential", map[string]any{"bot_id": id, "children": children})
	}
	panes, err := scanAll[string](ctx, c, inheritedPanesSQL, host, id)
	if err != nil {
		return err
	}
	if len(panes) > 0 {
		return conflict("live_children_use_credential", map[string]any{"bot_id": id, "child_panes": panes})
	}
	return nil
}

func prepareRotationRestart(ctx context.Context, c db.CoreConn, bot *db.Bot, host string) (string, error) {
	run, err := db.ActiveRun(ctx, c, bot.ID)
	if err != nil || run == nil {
		return "", err
	}
	var open, payload string
	found, err := scanRow(ctx, c, openRestartSQL, []any{bot.ID}, &open, &payload)
	if err != nil {
		return "", err
	}
	if found {
		if rotationPayload(payload) {
			return "", conflict("restart_pending", map[string]any{
				"credential_rotated": true, "restart_pending": true, "bot_id": bot.ID, "intent_id": open,
			})
		}
		return "", conflict("restart_in_progress", map[string]any{"bot_id": bot.ID, "intent_id": open})
	}
	return intents.InsertPendingOn(ctx, c, "restart", bot.ID, host, map[string]any{
		"credential_rotation": true, "opts": ports.StartOpts{}, "from_run_id": run.ID, "bot_name": bot.Name,
	}, reconcile.RotationIntentTTLSecs)
}

func rotationPayload(raw string) bool {
	v, err := serdejson.DecodeAny(raw)
	if err != nil {
		return false
	}
	m, _ := v.(map[string]any)
	rotation, _ := m["credential_rotation"].(bool)
	return rotation
}

func restartRotated(ctx context.Context, rt *Runtime, id, intentID string) (map[string]any, error) {
	body := func(extra map[string]any) map[string]any {
		extra["credential_rotated"], extra["bot_id"], extra["intent_id"] = true, id, intentID
		return extra
	}
	pending := func(detail string) error {
		rt.Restarts.RetryLater(intentID)
		return conflict("restart_pending", body(map[string]any{"restart_pending": true, "detail": detail}))
	}
	if out := rt.Restarts.DriveOnce(ctx, intentID); out.Retry() {
		return nil, pending(out.Why)
	}
	intent, err := rt.Intents.Get(ctx, intentID)
	switch {
	case err != nil:
		return nil, pending(intentUnreadable + ": " + err.Error())
	case intent == nil:
		return nil, pending(intentUnreadable)
	case intent.Status != "done":
		open := intent.Status == "pending" || intent.Status == "running"
		if intent.Status == "pending" {
			rt.Restarts.RetryLater(intentID)
		}
		reason := "restart_failed"
		if open {
			reason = "restart_pending"
		}
		return nil, conflict(reason, body(map[string]any{"restart_pending": open, "detail": intent.LastError}))
	}
	run, err := read(rt, func(q db.CoreConn) (*db.Run, error) { return db.ActiveRun(ctx, q, id) })
	switch {
	case err != nil:
		return nil, conflict("restart_result_unreadable", body(map[string]any{"restart_pending": false, "detail": err.Error()}))
	case run == nil:
		return nil, conflict("restart_result_unreadable", body(map[string]any{"restart_pending": false}))
	}
	return map[string]any{"credential_rotated": true, "restarted": true, "run_id": run.ID}, nil
}
