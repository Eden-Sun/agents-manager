package core

import (
	"context"
	"errors"
	"net/http"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/auth"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
)

func init() {
	write(http.MethodPut, "/api/projects/{id}/work-mode", putWorkMode)
}

type workModeIn struct {
	_        struct{} `serde:"WorkMode"`
	WorkMode bool     `json:"work_mode"`
}

func putWorkMode(ctx context.Context, rt *Runtime, r *http.Request) (map[string]any, error) {
	if rt.Config == nil || rt.Emit == nil || rt.Store == nil {
		return nil, notWired("projects")
	}
	id := r.PathValue("id")
	var b workModeIn
	if err := decodeBody(r, &b); err != nil {
		return nil, err
	}
	if p := principalOf(ctx); p.Kind == auth.Bot {
		var bot *db.Bot
		if err := rt.Store.Read(func(q db.CoreConn) (err error) {
			bot, err = db.Fetch[db.Bot](ctx, q, p.BotID)
			return err
		}); err != nil {
			return nil, up(err)
		}
		if bot == nil || bot.DeletedAt != nil || bot.ProjectID != id || bot.Role == nil || *bot.Role != "manager" || bot.ManagedBy == "child" {
			return nil, forbidden("not_project_manager")
		}
	}
	if err := SetWorkMode(ctx, rt, id, b.WorkMode); err != nil {
		return nil, err
	}
	return map[string]any{"project_id": id, "work_mode": b.WorkMode}, nil
}

func SetWorkMode(ctx context.Context, rt *Runtime, id string, on bool) error {
	return SetWorkModeIf(ctx, rt, id, on, nil)
}

func SetWorkModeIf(ctx context.Context, rt *Runtime, id string, on bool, precondition func(context.Context) error) error {
	ctx, done, err := settleContext(ctx)
	if err != nil {
		return err
	}
	defer done()
	patch := ProjectPatch{WorkMode: &on}
	var refused error
	if precondition != nil {
		patch.Precondition = func(ctx context.Context) error {
			refused = precondition(ctx)
			return refused
		}
	}
	if err := rt.Config.PatchProject(ctx, id, patch); err != nil {
		if refused != nil {
			return refused
		}
		if errors.Is(err, ErrNoProject) {
			return notFound("project")
		}
		return projectionErr(err)
	}
	rt.Emit("project_changed", map[string]any{"project_id": id})
	return nil
}
