package hostgh

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"sync/atomic"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/api/axumbody"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/api/axumjson"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/auth"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/runners/ghauth"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/serdejson"
)

const group = "hostgh"

type GitHubAuth interface {
	Status(ctx context.Context, host string) (map[string]any, error)
	Login(ctx context.Context, host string, mode, user *string) (map[string]any, error)
	Cancel(ctx context.Context, host string) (map[string]any, error)
}

var _ GitHubAuth = ghauth.Service{}

type Runtime struct {
	GitHub   GitHubAuth
	Shutdown context.Context
}

var current atomic.Pointer[Runtime]

func Configure(rt Runtime) { current.Store(&rt) }

func Reset() { current.Store(nil) }

func init() {
	deps.RouteGroup("/api/hosts/{name}/gh", group, deps.UserOnly, serve(status))
	deps.RouteWrite(http.MethodPost, "/api/hosts/{name}/gh/login", group, deps.UserAndBot, serve(login))
	deps.RouteWrite(http.MethodPost, "/api/hosts/{name}/gh/cancel", group, deps.UserOnly, serve(cancel))
}

type handler func(gh GitHubAuth, r *http.Request) (map[string]any, error)

func serve(h handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rt := current.Load()
		if rt == nil || rt.GitHub == nil {
			deps.Proxy(w, r)
			return
		}
		out, err := h(rt.GitHub, r)
		if errors.Is(err, axumjson.ErrBodyUnread) {
			axumbody.Unreadable(w, r)
			return
		}
		if err != nil {
			writeErr(w, err)
			return
		}
		writeJSON(w, http.StatusOK, out)
	})
}

func requireUser(r *http.Request) error {
	p, ok := auth.FromContext(r.Context())
	if !ok {
		return &ports.LcError{Kind: ports.LcForbidden, Body: map[string]any{"error": "forbidden", "reason": "principal_unknown"}}
	}
	if p.Kind != auth.User {
		return &ports.LcError{Kind: ports.LcForbidden, Body: map[string]any{"error": "forbidden", "reason": "user_only"}}
	}
	return nil
}

func status(gh GitHubAuth, r *http.Request) (map[string]any, error) {
	if err := requireUser(r); err != nil {
		return nil, err
	}
	return gh.Status(r.Context(), r.PathValue("name"))
}

type loginBody struct {
	_    struct{} `serde:"GhLoginBody"`
	Mode *string  `json:"mode"`
	User *string  `json:"user"`
}

func login(gh GitHubAuth, r *http.Request) (map[string]any, error) {
	var b loginBody
	if err := axumjson.Body(r, &b); err != nil {
		return nil, err
	}
	if err := requireUser(r); err != nil {
		return nil, err
	}
	ctx, cancel := context.WithCancel(context.WithoutCancel(r.Context()))
	defer cancel()
	if rt := current.Load(); rt != nil && rt.Shutdown != nil {
		stop := context.AfterFunc(rt.Shutdown, cancel)
		defer stop()
	}
	return gh.Login(ctx, r.PathValue("name"), b.Mode, b.User)
}

func cancel(gh GitHubAuth, r *http.Request) (map[string]any, error) {
	if err := requireUser(r); err != nil {
		return nil, err
	}
	return gh.Cancel(r.Context(), r.PathValue("name"))
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	raw, err := serdejson.Marshal(v)
	if err != nil {
		slog.Warn("hostgh 回應序列化失敗", "error", err)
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
	var lc *ports.LcError
	if !errors.As(err, &lc) {
		lc = &ports.LcError{Kind: ports.LcUpstream, Message: ghauth.RedactSecrets(err.Error())}
	}
	if lc.Body != nil {
		writeJSON(w, lc.HTTPStatus(), lc.Body)
		return
	}
	switch lc.Kind {
	case ports.LcNotFound:
		writeJSON(w, http.StatusNotFound, map[string]any{"error": "not_found", "what": lc.Message})
	case ports.LcBad:
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "bad_request", "message": lc.Message})
	case ports.LcUpstream, ports.LcNotFoundValue, ports.LcConflict, ports.LcBadValue, ports.LcUnprocessable, ports.LcForbidden, ports.LcUnavailable, ports.LcUncommitted:
		writeJSON(w, http.StatusBadGateway, map[string]any{"error": "upstream", "message": lc.Error()})
	}
}
