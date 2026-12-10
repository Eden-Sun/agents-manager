package core

import (
	"net/http"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/api/apierr"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/auth"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps"
)

func init() {
	deps.RouteWrite(http.MethodPost, "/api/turns/{id}/withdraw", Group, deps.UserAndBot, ready(withdrawTurn))
	deps.RouteWrite(http.MethodPost, "/api/turns/{id}/abandon", Group, deps.UserAndBot, ready(abandonTurn))
}

func withdrawTurn(w http.ResponseWriter, r *http.Request, rt *Runtime) {
	turn := r.PathValue("id")
	if p := principal(r); p.Kind == auth.Bot {
		if err := rt.Withdraw.WithdrawTurnBySender(r.Context(), turn, p.BotID); err != nil {
			writeTurnErr(w, err)
			return
		}
		apierr.JSON(w, http.StatusOK, map[string]any{"withdrawn": true})
		return
	}
	restored, err := rt.Withdraw.WithdrawTurn(r.Context(), turn)
	if err != nil {
		writeTurnErr(w, err)
		return
	}
	attachments := restored.Attachments
	if attachments == nil {
		attachments = []string{}
	}
	apierr.JSON(w, http.StatusOK, map[string]any{"text": restored.Text, "attachments": attachments})
}

func abandonTurn(w http.ResponseWriter, r *http.Request, rt *Runtime) {
	if err := rt.Abandon.AbandonTurn(r.Context(), r.PathValue("id")); err != nil {
		writeTurnErr(w, err)
		return
	}
	apierr.JSON(w, http.StatusOK, map[string]any{})
}
