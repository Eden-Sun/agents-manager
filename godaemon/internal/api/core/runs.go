package core

import (
	"context"
	"net/http"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/api/axumjson"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/stop"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

type Stopper interface {
	StopBot(ctx context.Context, bot ports.BotID) (bool, error)
	InterruptTurn(ctx context.Context, bot ports.BotID, expect *ports.TurnID) error
	AbortTurns(ctx context.Context, bot ports.BotID, target *stop.AbortTarget) (stop.AbortResult, error)
}

func init() {
	deps.RouteWrite(http.MethodPost, "/api/bots/{id}/stop", Group, deps.UserAndBot, ready(stopBot))
	deps.RouteWrite(http.MethodPost, "/api/bots/{id}/interrupt", Group, deps.UserAndBot, ready(interruptBot))
	deps.RouteWrite(http.MethodPost, "/api/bots/{id}/abort", Group, deps.UserAndBot, ready(abortBot))
}

func stopBot(w http.ResponseWriter, r *http.Request, rt *Runtime) {
	had, err := rt.Stop.StopBot(context.WithoutCancel(r.Context()), r.PathValue("id"))
	if err != nil {
		writeErr(w, err)
		return
	}
	if !had {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{})
}

func interruptBot(w http.ResponseWriter, r *http.Request, rt *Runtime) {
	var turn *string
	if _, ok := optionalBody(r, map[string]axumjson.Field{"turn_id": {Dst: &turn}}); !ok {
		deps.Proxy(w, r)
		return
	}
	if err := rt.Stop.InterruptTurn(r.Context(), r.PathValue("id"), turn); err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{})
}

func abortBot(w http.ResponseWriter, r *http.Request, rt *Runtime) {
	q := r.URL.Query()
	runID, hasRun := q["expected_run_id"]
	turnID, hasTurn := q["expected_turn_id"]
	var target *stop.AbortTarget
	switch {
	case !hasRun && !hasTurn:
	case hasRun && hasTurn && runID[0] != "" && turnID[0] != "":
		target = &stop.AbortTarget{RunID: runID[0], TurnID: turnID[0]}
	default:
		writeErr(w, bad("expected_run_id and expected_turn_id must be given together"))
		return
	}
	out, err := rt.Stop.AbortTurns(r.Context(), r.PathValue("id"), target)
	if err != nil {
		writeErr(w, err)
		return
	}
	aborted := out.Aborted
	if aborted == nil {
		aborted = []ports.TurnID{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"aborted": aborted, "keys_sent": out.KeysSent, "key_error": out.KeyError})
}
