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
	var b struct {
		_      struct{} `serde:"InterruptBody"`
		TurnID *string  `json:"turn_id"`
	}
	if !decodeOptionalJSON(w, r, &b) {
		return
	}
	if err := rt.Stop.InterruptTurn(r.Context(), r.PathValue("id"), b.TurnID); err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{})
}

func abortBot(w http.ResponseWriter, r *http.Request, rt *Runtime) {
	var runID, turnID *string
	if !decodeQuery(w, r, axumjson.Option("expected_run_id", &runID), axumjson.Option("expected_turn_id", &turnID)) {
		return
	}
	var target *stop.AbortTarget
	switch {
	case runID == nil && turnID == nil:
	case runID != nil && turnID != nil && *runID != "" && *turnID != "":
		target = &stop.AbortTarget{RunID: *runID, TurnID: *turnID}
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
