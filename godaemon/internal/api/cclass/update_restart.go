package cclass

import (
	"context"
	"log/slog"
	"net/http"
	"sync"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/api/axumjson"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/gosafe"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

func init() {
	routeWrite(http.MethodPost, "/api/bots/update-restart", deps.UserOnly, postUpdateRestart)
	routeWrite(http.MethodDelete, "/api/bots/update-restart", deps.UserOnly, deleteUpdateRestart)
}

type updateRestartBody struct {
	_      struct{} `serde:"Body"`
	BotIDs []string `json:"bot_ids" serde:"default"`
}

func updateRestartSnapshot(ctx context.Context, s *db.CoreStore) (map[string]any, error) {
	var ids []string
	err := s.Read(func(c db.CoreConn) error {
		var err error
		ids, err = db.ListUpdateRestart(ctx, c)
		return err
	})
	if err != nil {
		return nil, up(err)
	}
	if ids == nil {
		ids = []string{}
	}
	return map[string]any{"bot_ids": ids}, nil
}

func publishUpdateRestart(ctx context.Context, rt *Runtime) {
	snap, err := updateRestartSnapshot(ctx, rt.Store)
	if err != nil {
		return
	}
	rt.emit("update_restart_changed", snap)
}

func postUpdateRestart(ctx context.Context, q request) (any, error) {
	if err := q.userOnly(); err != nil {
		return nil, err
	}
	var body updateRestartBody
	if err := axumjson.Body(q.Request, &body); err != nil {
		return nil, err
	}
	rt := q.rt
	if rt.Store == nil {
		return nil, notWired("db")
	}
	if rt.Due == nil {
		return nil, notWired("bulk_restart")
	}
	ids := make([]string, 0, len(body.BotIDs))
	for _, id := range body.BotIDs {
		var bot *db.Bot
		err := rt.Store.Read(func(c db.CoreConn) error {
			var err error
			bot, err = db.Fetch[db.Bot](ctx, c, id)
			return err
		})
		if err != nil {
			return nil, up(err)
		}
		if bot == nil || bot.DeletedAt != nil {
			return nil, notFound("bot " + id)
		}
		if bot.ManagedBy == "child" || (bot.ParentBotID != nil && *bot.ParentBotID != "") {
			return nil, ports.NewLcConflict("child_restart_forbidden", map[string]any{
				"bot_id": id, "message": "子 agent 一律由父 bot 重開，不能排自動重啟",
			})
		}
		ids = append(ids, id)
	}
	if err := ScheduleIDs(ctx, rt, ids); err != nil {
		return nil, err
	}
	return updateRestartSnapshot(ctx, rt.Store)
}

func ScheduleIDs(ctx context.Context, rt *Runtime, ids []string) error {
	if _, err := db.ScheduleUpdateRestart(ctx, rt.Store, ids); err != nil {
		return up(err)
	}
	publishUpdateRestart(ctx, rt)
	for _, id := range ids {
		Schedule(rt, id)
	}
	return nil
}

func deleteUpdateRestart(ctx context.Context, q request) (any, error) {
	if err := q.userOnly(); err != nil {
		return nil, err
	}
	var body updateRestartBody
	if err := axumjson.Body(q.Request, &body); err != nil {
		return nil, err
	}
	rt := q.rt
	if rt.Store == nil {
		return nil, notWired("db")
	}
	if err := db.CancelUpdateRestart(ctx, rt.Store, body.BotIDs); err != nil {
		return nil, up(err)
	}
	publishUpdateRestart(ctx, rt)
	return updateRestartSnapshot(ctx, rt.Store)
}

func ForcedRestartDone(ctx context.Context, rt *Runtime, botID string) {
	if cleared, err := db.ClearUpdateRestart(ctx, rt.Store, botID); err == nil && cleared {
		publishUpdateRestart(ctx, rt)
	}
}

var retryAfter = []time.Duration{3 * time.Second, 10 * time.Second, 30 * time.Second, 60 * time.Second, 120 * time.Second}

func worthRetrying(why string) bool {
	switch why {
	case "turn_in_flight", "background_jobs", "unknown_status", "not_running", "state_unreadable":
		return true
	}
	return false
}

func Schedule(rt *Runtime, botID string) {
	ctx := rt.background()
	go func() {
		defer gosafe.Recover("cclass.Schedule")
		tries := 0
		for {
			out, ok := RunOnce(ctx, rt, botID)
			if !ok || out.Kind != DueNotYet || !worthRetrying(out.Reason) || tries >= len(retryAfter) {
				return
			}
			if !rt.sleep(ctx, retryAfter[tries]) {
				return
			}
			tries++
		}
	}()
}

var inProgress = struct {
	sync.Mutex
	ids map[string]bool
}{ids: map[string]bool{}}

func RunOnce(ctx context.Context, rt *Runtime, botID string) (DueOutcome, bool) {
	if rt.Store == nil || rt.Due == nil {
		return DueOutcome{}, false
	}
	var scheduled bool
	err := rt.Store.Read(func(c db.CoreConn) error {
		var err error
		scheduled, err = db.IsUpdateRestartScheduled(ctx, c, botID)
		return err
	})
	if err != nil || !scheduled {
		return DueOutcome{}, false
	}
	inProgress.Lock()
	if inProgress.ids[botID] {
		inProgress.Unlock()
		return DueOutcome{}, false
	}
	inProgress.ids[botID] = true
	inProgress.Unlock()
	out := rt.Due.RestartOneWhenDue(ctx, botID)
	inProgress.Lock()
	delete(inProgress.ids, botID)
	inProgress.Unlock()
	switch {
	case out.Kind == DueRestarted || out.Kind == DueDropped:
		_, _ = db.ClearUpdateRestart(ctx, rt.Store, botID)
		publishUpdateRestart(ctx, rt)
	case out.Kind == DueNotYet:
		slog.Debug("scheduled update restart not due yet", "bot", botID, "why", out.Reason)
	}
	return out, true
}
