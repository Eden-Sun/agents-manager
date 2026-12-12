package core

import (
	"context"
	"net/http"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/prompt"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lowpriority"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lowpriority/lpops"
)

type BotLogin interface {
	Login(ctx context.Context, bot string) (prompt.LoginOut, error)
}

type LowPriorityPress interface {
	Press(ctx context.Context, bot db.Bot) (lowpriority.Action, string, error)
}

func init() {
	deps.RouteWrite(http.MethodPost, "/api/bots/{id}/login", Group, deps.UserAndBot, ready(loginBot))
	deps.RouteWrite(http.MethodPost, "/api/bots/{id}/low-priority", Group, deps.UserAndBot, ready(lowPriorityBot))
}

func loginBot(w http.ResponseWriter, r *http.Request, rt *Runtime) {
	if rt.Login == nil {
		writeErr(w, notWired("bot login"))
		return
	}
	out, err := rt.Login.Login(r.Context(), r.PathValue("id"))
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

func lowPriorityBot(w http.ResponseWriter, r *http.Request, rt *Runtime) {
	if rt.LowPrio == nil {
		writeErr(w, notWired("low priority"))
		return
	}
	var bot *db.Bot
	err := rt.Store.Read(func(q db.CoreConn) error {
		var err error
		bot, err = db.Fetch[db.Bot](r.Context(), q, r.PathValue("id"))
		return err
	})
	if err != nil {
		writeErr(w, upstreamErr(err))
		return
	}
	if bot == nil {
		writeErr(w, notFound("bot"))
		return
	}
	action, runID, err := rt.LowPrio.Press(r.Context(), *bot)
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"action": lpops.ActionName(action), "run_id": runID})
}
