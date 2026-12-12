package core

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"strconv"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/api/axumjson"
	apibotrt "github.com/Eden-Sun/agents-manager/godaemon/internal/apibot/runtime"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/kinds"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

type APISessions interface {
	FreshTarget(ctx context.Context, bot string) (apibotrt.FreshAvailability, apibotrt.FreshTarget, error)
	ExplicitRetire(ctx context.Context, bot string, target apibotrt.FreshTarget) error
}

const sqlRetirePreflight = "SELECT s.generation FROM api_bot_sessions s JOIN bots b ON b.id=s.bot_id WHERE s.id=? AND s.bot_id=? AND s.retired_at IS NULL AND b.kind IN " + kinds.APISQLList + " AND b.deleted_at IS NULL"

func init() {
	deps.RouteGroup("/api/bots/{id}/api_fresh_target", Group, deps.UserOnly, ready(apiFreshTarget))
	deps.RouteWrite(http.MethodPost, "/api/bots/{id}/api-session/retire", Group, deps.UserOnly, ready(retireAPISession))
}

func apiFreshTarget(w http.ResponseWriter, r *http.Request, rt *Runtime) {
	if rt.APISessions == nil {
		writeErr(w, notWired("api_sessions"))
		return
	}
	availability, target, err := rt.APISessions.FreshTarget(r.Context(), r.PathValue("id"))
	if err != nil {
		writeErr(w, err)
		return
	}
	switch availability {
	case apibotrt.FreshAvailable:
		writeJSON(w, http.StatusOK, map[string]any{"availability": "available", "session_id": target.SessionID, "generation": target.Generation})
	case apibotrt.FreshNone:
		writeJSON(w, http.StatusOK, map[string]any{"availability": "none"})
	case apibotrt.FreshUnavailable:
		writeJSON(w, http.StatusOK, map[string]any{"availability": "unavailable"})
	default:
		writeJSON(w, http.StatusOK, map[string]any{"availability": "unavailable"})
	}
}

func retireAPISession(w http.ResponseWriter, r *http.Request, rt *Runtime) {
	body, ok := axumjson.DecodeValue(r)
	if !ok {
		deps.Proxy(w, r)
		return
	}
	bot := r.PathValue("id")
	target, ok := parseRetireTarget(body)
	if !ok {
		writeErr(w, bad("api_fresh_target_required"))
		return
	}
	if err := rt.retirePreflight(r.Context(), bot, target); err != nil {
		writeErr(w, err)
		return
	}
	if rt.APISessions == nil {
		writeErr(w, notWired("api_sessions"))
		return
	}
	if err := rt.APISessions.ExplicitRetire(r.Context(), bot, target); err != nil {
		mapped := retireErr(err)
		slog.Warn("api session retire refused", "bot", bot, "generation", target.Generation, "error", mapped.Message, "kind", mapped.Kind)
		writeErr(w, mapped)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"result": "cleared", "session_id": target.SessionID, "generation": target.Generation})
}

func parseRetireTarget(body any) (apibotrt.FreshTarget, bool) {
	fields, _ := body.(map[string]any)
	session, _ := fields["session_id"].(string)
	number, _ := fields["generation"].(json.Number)
	generation, err := strconv.ParseInt(number.String(), 10, 64)
	if err != nil || generation <= 0 || session == "" || len(session) > 128 {
		return apibotrt.FreshTarget{}, false
	}
	for _, c := range []byte(session) {
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '-' || c == '_') {
			return apibotrt.FreshTarget{}, false
		}
	}
	return apibotrt.FreshTarget{SessionID: session, Generation: generation}, true
}

func (rt *Runtime) retirePreflight(ctx context.Context, bot string, target apibotrt.FreshTarget) error {
	var generation int64
	found := false
	if err := rt.Store.Read(func(q db.CoreConn) error {
		rows, err := q.QueryContext(ctx, sqlRetirePreflight, target.SessionID, bot)
		if err != nil {
			return err
		}
		defer rows.Close()
		if rows.Next() {
			found = true
			if err := rows.Scan(&generation); err != nil {
				return err
			}
		}
		return rows.Err()
	}); err != nil {
		return upMsg("api_retire_storage")
	}
	if !found {
		return &ports.LcError{Kind: ports.LcNotFoundValue, Body: map[string]any{"error": "not_found", "reason": "api_session_not_found"}}
	}
	if generation != target.Generation {
		return retireFenceMismatch()
	}
	return nil
}

func retireFenceMismatch() *ports.LcError {
	return conflict("api_fresh_target_mismatch", nil)
}

func retireErr(err error) *ports.LcError {
	var lc *ports.LcError
	if errors.As(err, &lc) && lc.Kind == ports.LcUnavailable {
		return lc
	}
	switch {
	case errors.Is(err, apibotrt.RetireIdentityMismatch):
		return retireFenceMismatch()
	case errors.Is(err, apibotrt.RetireBusy):
		return upMsg("api_retire_busy")
	case errors.Is(err, apibotrt.RetireUnresolved):
		return upMsg("api_retire_unresolved")
	case errors.Is(err, apibotrt.RetireStorage):
		return upMsg("api_retire_storage")
	}
	return upMsg("api_retire_unconfirmed")
}
