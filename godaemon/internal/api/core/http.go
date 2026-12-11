package core

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"mime"
	"net/http"
	"strings"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/auth"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/serdejson"
)

const group = "core"

const maxBody = 2 << 20

type handlerFunc func(ctx context.Context, rt *Runtime, r *http.Request) (map[string]any, error)

func read(pattern string, h handlerFunc) {
	deps.RouteGroup(pattern, group, deps.UserAndBot, serve(h))
}

func write(method, pattern string, h handlerFunc) {
	deps.RouteWrite(method, pattern, group, deps.UserAndBot, serve(h))
}

func serve(h handlerFunc) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rt := runtime.Load()
		if rt == nil {
			deps.Proxy(w, r)
			return
		}
		p, ok := auth.FromContext(r.Context())
		if !ok {
			writeErr(w, &ports.LcError{Kind: ports.LcForbidden, Body: map[string]any{"error": "forbidden", "reason": "principal_unknown"}})
			return
		}
		ctx := withPrincipal(r.Context(), p)
		out, err := h(ctx, rt, r.WithContext(ctx))
		if err != nil {
			writeServeErr(w, err)
			return
		}
		writeJSON(w, http.StatusOK, out)
	})
}

type principalKey struct{}

func withPrincipal(ctx context.Context, p auth.Principal) context.Context {
	return context.WithValue(ctx, principalKey{}, p)
}

func principalOf(ctx context.Context) auth.Principal {
	p, _ := ctx.Value(principalKey{}).(auth.Principal)
	return p
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	raw, err := serdejson.Marshal(v)
	if err != nil {
		slog.Warn("core 回應序列化失敗", "error", err)
		w.WriteHeader(http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = w.Write(raw)
}

var errNoContent = errors.New("no content")

func writeServeErr(w http.ResponseWriter, err error) {
	if errors.Is(err, errNoContent) {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	var br *bodyRejection
	if errors.As(err, &br) {
		writeJSON(w, br.status, map[string]any{"error": "bad_request", "message": br.message})
		return
	}
	var lc *ports.LcError
	if errors.As(err, &lc) {
		writeErr(w, lc)
		return
	}
	writeErr(w, up(err))
}

func up(err error) *ports.LcError {
	var lc *ports.LcError
	if errors.As(err, &lc) && lc.Kind == ports.LcUpstream {
		return &ports.LcError{Kind: ports.LcUpstream, Message: upstreamMessage(lc)}
	}
	return &ports.LcError{Kind: ports.LcUpstream, Message: err.Error()}
}

func upMsg(message string) *ports.LcError {
	return &ports.LcError{Kind: ports.LcUpstream, Message: message}
}

func notFound(what string) *ports.LcError {
	return &ports.LcError{Kind: ports.LcNotFound, Message: what}
}

func conflict(reason string, extra map[string]any) *ports.LcError {
	return ports.NewLcConflict(reason, extra)
}

func forbidden(reason string) *ports.LcError {
	return &ports.LcError{Kind: ports.LcForbidden, Body: map[string]any{"error": "forbidden", "reason": reason}}
}

func notWired(what string) *ports.LcError {
	return &ports.LcError{Kind: ports.LcUnavailable, Body: map[string]any{
		"error": "unavailable", "reason": "not_wired", "what": what, "retryable": false,
	}}
}

type bodyRejection struct {
	status  int
	message string
}

func (b *bodyRejection) Error() string { return b.message }

func decodeBody(r *http.Request, v any) error {
	raw, err := io.ReadAll(io.LimitReader(r.Body, maxBody+1))
	if err != nil || len(raw) > maxBody {
		return &bodyRejection{status: http.StatusRequestEntityTooLarge, message: "Failed to buffer the request body: length limit exceeded"}
	}
	mt, _, perr := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if perr != nil || !(mt == "application/json" || (strings.HasPrefix(mt, "application/") && strings.HasSuffix(mt, "+json"))) {
		return &bodyRejection{status: http.StatusUnsupportedMediaType, message: "Expected request with `Content-Type: application/json`"}
	}
	if !json.Valid(raw) {
		return &bodyRejection{status: http.StatusBadRequest, message: "Failed to parse the request body as JSON"}
	}
	if err := serdejson.Unmarshal(raw, v); err != nil {
		return &bodyRejection{status: http.StatusUnprocessableEntity, message: "Failed to deserialize the JSON body into the target type: " + strings.TrimPrefix(err.Error(), "serdejson: ")}
	}
	return nil
}
