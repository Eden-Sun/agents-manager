package core

import (
	"errors"
	"net/http"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/api/apierr"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/runners/relay"
)

func init() {
	deps.RouteWrite(http.MethodPost, "/api/relay-requests/{id}/withdraw", Group, deps.UserAndBot, ready(withdrawRelayRequest))
}

func withdrawRefusalMessage(reason string) string {
	switch reason {
	case "already_withdrawn":
		return "This request has already been withdrawn."
	case "already_failed":
		return "This request has already failed; there is nothing to withdraw."
	case "already_answered":
		return "The target has already answered this request."
	case "already_notified":
		return "The result of this request has already been delivered to the sender."
	default:
		return "The target has already received this request."
	}
}

func withdrawRelayRequest(w http.ResponseWriter, r *http.Request, rt *Runtime) {
	if rt.Relay == nil {
		writeErr(w, notWired("relay"))
		return
	}
	callerBot := ""
	if id, ok := principal(r).CallerBot(); ok {
		callerBot = id
	}
	id := r.PathValue("id")
	marker, err := rt.Relay.WithdrawRequest(r.Context(), id, callerBot)
	var refusal relay.WithdrawRefusal
	switch {
	case errors.Is(err, relay.ErrWithdrawNotFound) && callerBot != "":
		writeJSON(w, http.StatusForbidden, map[string]any{"error": "forbidden", "reason": "bot_resource_scope", "bot_id": callerBot})
	case errors.Is(err, relay.ErrWithdrawNotFound):
		writeErr(w, notFound("relay request"))
	case errors.Is(err, relay.ErrWithdrawForbidden):
		writeJSON(w, http.StatusForbidden, map[string]any{"error": "forbidden", "reason": "bot_resource_scope", "bot_id": callerBot})
	case errors.As(err, &refusal):
		writeErr(w, conflict(refusal.Reason, map[string]any{"request_id": id, "message": withdrawRefusalMessage(refusal.Reason)}))
	case err != nil:
		writeErr(w, upstreamErr(err))
	default:
		apierr.JSON(w, http.StatusOK, map[string]any{"withdrawn": true, "request_id": id, "error": marker})
	}
}
