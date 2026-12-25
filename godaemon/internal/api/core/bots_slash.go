package core

import (
	"context"
	"net/http"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/prompt"
)

type BotLogin interface {
	Login(ctx context.Context, bot string) (prompt.LoginOut, error)
}

func init() {
	deps.RouteWrite(http.MethodPost, "/api/bots/{id}/login", Group, deps.UserAndBot, ready(loginBot))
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
