package hostchain

import (
	"errors"
	"log/slog"
	"net/http"
	"strconv"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/api/axumbody"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/api/axumjson"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/auth"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/serdejson"
)

func serve(ready func(*Runtime) bool, h func(rt *Runtime, r *http.Request) (int, any, error)) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rt := current.Load()
		if !ready(rt) {
			deps.Proxy(w, r)
			return
		}
		status, out, err := h(rt, r)
		if errors.Is(err, axumjson.ErrBodyUnread) {
			axumbody.Unreadable(w, r)
			return
		}
		if err != nil {
			writeErr(w, err)
			return
		}
		writeJSON(w, status, out)
	})
}

func requireUser(r *http.Request) error {
	p, ok := auth.FromContext(r.Context())
	if !ok {
		return forbidden("principal_unknown")
	}
	if p.Kind != auth.User {
		return forbidden("user_only")
	}
	return nil
}

func forbidden(reason string) *ports.LcError {
	return &ports.LcError{Kind: ports.LcForbidden, Body: map[string]any{"error": "forbidden", "reason": reason}}
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	raw, err := serdejson.Marshal(v)
	if err != nil {
		slog.Warn("hostchain 回應序列化失敗", "error", err)
		w.WriteHeader(http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = w.Write(raw)
}

func writeErr(w http.ResponseWriter, err error) {
	if axumjson.WriteRefused(w, err) {
		return
	}
	var e *ports.LcError
	if !errors.As(err, &e) {
		e = &ports.LcError{Kind: ports.LcUpstream, Message: err.Error()}
	}
	switch e.Kind {
	case ports.LcNotFound:
		writeJSON(w, http.StatusNotFound, map[string]any{"error": "not_found", "what": e.Message})
	case ports.LcBad:
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "bad_request", "message": e.Message})
	case ports.LcUpstream:
		writeJSON(w, http.StatusBadGateway, map[string]any{"error": "upstream", "message": e.Error()})
	case ports.LcUnavailable:
		retry := int64(10)
		if n, ok := e.Body["retry_after_secs"].(int64); ok {
			retry = max(n, 1)
		}
		w.Header().Set("Retry-After", strconv.FormatInt(retry, 10))
		writeJSON(w, http.StatusServiceUnavailable, e.Body)
	case ports.LcNotFoundValue, ports.LcConflict, ports.LcBadValue, ports.LcUnprocessable, ports.LcForbidden, ports.LcUncommitted:
		writeJSON(w, e.HTTPStatus(), e.Body)
	default:
		writeJSON(w, e.HTTPStatus(), e.Body)
	}
}
