package hostlogin

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"runtime"
	"strconv"
	"strings"
	"sync/atomic"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/api/axumjson"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/auth"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/hosts"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/runners/hostshell"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/runners/quota"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/serdejson"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/upstreamupdate"
)

const Group = "hostlogin"

type Identities interface {
	Auth(ctx context.Context, host, identity string, logout bool) (hostshell.Shell, error)
	Recheck(ctx context.Context, host, identity string) *bool
	LogoutKind(ctx context.Context, host, kind string) (hostshell.Shell, error)
}

type AgyLogout interface {
	Logout(ctx context.Context, host string) (bool, error)
}

type Prelogin interface {
	Run(ctx context.Context, host, kind string) upstreamupdate.PreloginResult
}

type Installer interface {
	Start(ctx context.Context, host, kind string, installID *string) (map[string]any, error)
	ViaBot(ctx context.Context, host, kind, viaBotID string) (ports.PromptOut, error)
}

type Runtime struct {
	Identities Identities
	AgyLogout  AgyLogout
	Prelogin   Prelogin
	Installer  Installer
}

var current atomic.Pointer[Runtime]

func Configure(rt Runtime) { current.Store(&rt) }

func Reset() { current.Store(nil) }

type handler func(rt *Runtime, r *http.Request) (any, error)

var errProxy = errors.New("hostlogin: hand the request to Rust")

func unwired() error {
	if d := deps.Current(); d != nil && d.Live {
		return &ports.LcError{Kind: ports.LcUnavailable, Body: map[string]any{"error": "unavailable", "reason": "live_not_wired"}}
	}
	return errProxy
}

func init() {
	write := func(pattern string, a deps.Access, h handler) {
		deps.RouteWrite(http.MethodPost, pattern, Group, a, serve(h))
	}
	write("/api/hosts/{name}/identities/{identity}/login", deps.UserAndBot, identityAuth(false))
	write("/api/hosts/{name}/identities/{identity}/logout", deps.UserAndBot, identityAuth(true))
	write("/api/hosts/{name}/identities/{identity}/recheck", deps.UserAndBot, recheck)
	write("/api/hosts/{name}/agy/logout", deps.UserAndBot, agyLogout)
	write("/api/hosts/{name}/kinds/{kind}/logout", deps.UserAndBot, kindLogout)
	write("/api/hosts/{name}/kinds/{kind}/prelogin-update", deps.UserOnly, prelogin)
	write("/api/hosts/{name}/tools/install", deps.UserAndBot, installTool)
}

func serve(h handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rt := current.Load()
		if rt == nil {
			deps.Proxy(w, r)
			return
		}
		out, err := h(rt, r)
		if errors.Is(err, errProxy) || errors.Is(err, axumjson.ErrBodyUnread) {
			deps.Proxy(w, r)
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
	if p, ok := auth.FromContext(r.Context()); !ok || p.Kind != auth.User {
		return &ports.LcError{Kind: ports.LcForbidden, Body: map[string]any{"error": "forbidden", "reason": "user_only"}}
	}
	return nil
}

type shellOut struct {
	Host         string `json:"host"`
	HerdrSession string `json:"herdr_session"`
	WorkspaceID  string `json:"workspace_id"`
	TabID        string `json:"tab_id"`
	PaneID       string `json:"pane_id"`
	CWD          string `json:"cwd"`
	CreatedAt    string `json:"created_at"`
}

func shellJSON(s hostshell.Shell, err error) (any, error) {
	if err != nil {
		return nil, err
	}
	return shellOut(s), nil
}

func identityAuth(logout bool) handler {
	return func(rt *Runtime, r *http.Request) (any, error) {
		if rt.Identities == nil {
			return nil, unwired()
		}
		if err := requireUser(r); err != nil {
			return nil, err
		}
		return shellJSON(rt.Identities.Auth(r.Context(), r.PathValue("name"), r.PathValue("identity"), logout))
	}
}

func recheck(rt *Runtime, r *http.Request) (any, error) {
	if rt.Identities == nil {
		return nil, unwired()
	}
	if err := requireUser(r); err != nil {
		return nil, err
	}
	return map[string]any{"logged_in": rt.Identities.Recheck(r.Context(), r.PathValue("name"), r.PathValue("identity"))}, nil
}

func agyLogout(rt *Runtime, r *http.Request) (any, error) {
	if rt.AgyLogout == nil {
		return nil, unwired()
	}
	if err := requireUser(r); err != nil {
		return nil, err
	}
	host := r.PathValue("name")
	removed, err := rt.AgyLogout.Logout(r.Context(), host)
	switch {
	case errors.Is(err, quota.ErrAgyLogoutUnknownHost):
		return nil, &ports.LcError{Kind: ports.LcNotFound, Message: "host"}
	case errors.Is(err, quota.ErrAgyLogoutSuperseded):
		return nil, ports.NewLcConflict("host_superseded", map[string]any{"host": host, "retryable": true})
	case err != nil:
		return nil, &ports.LcError{Kind: ports.LcUpstream, Message: err.Error(), Cause: err}
	}
	return map[string]any{"removed": removed}, nil
}

func kindLogout(rt *Runtime, r *http.Request) (any, error) {
	if r.PathValue("kind") == "agy" {
		return agyLogout(rt, r)
	}
	if rt.Identities == nil {
		return nil, unwired()
	}
	if err := requireUser(r); err != nil {
		return nil, err
	}
	return shellJSON(rt.Identities.LogoutKind(r.Context(), r.PathValue("name"), r.PathValue("kind")))
}

func prelogin(rt *Runtime, r *http.Request) (any, error) {
	if rt.Prelogin == nil {
		return nil, unwired()
	}
	if err := requireUser(r); err != nil {
		return nil, err
	}
	host, kind := r.PathValue("name"), r.PathValue("kind")
	res := rt.Prelogin.Run(r.Context(), host, kind)
	return map[string]any{"host": host, "kind": kind, "state": res.State, "from": res.From, "to": res.To, "reason": res.Reason}, nil
}

type installToolIn struct {
	_         struct{} `serde:"InstallTool"`
	Kind      string   `json:"kind"`
	ViaBotID  *string  `json:"via_bot_id" serde:"default"`
	InstallID *string  `json:"install_id" serde:"default"`
}

func installTool(rt *Runtime, r *http.Request) (any, error) {
	if rt.Installer == nil {
		return nil, unwired()
	}
	var b installToolIn
	if err := axumjson.Body(r, &b); err != nil {
		return nil, err
	}
	if err := requireUser(r); err != nil {
		return nil, err
	}
	host := r.PathValue("name")
	if runtime.GOOS == "windows" && host == hosts.LocalHost {
		return nil, &ports.LcError{Kind: ports.LcUnprocessable, Body: map[string]any{
			"error": "unsupported_on_windows", "reason": "unsupported_on_windows", "feature": "CLI installer",
		}}
	}
	if b.ViaBotID != nil {
		if bot := strings.TrimSpace(*b.ViaBotID); bot != "" {
			out, err := rt.Installer.ViaBot(r.Context(), host, b.Kind, bot)
			if err != nil {
				return nil, err
			}
			return map[string]any{"turn_id": out.TurnID, "message_id": out.MessageID, "delivery": out.Delivery}, nil
		}
	}
	return rt.Installer.Start(r.Context(), host, b.Kind, b.InstallID)
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	raw, err := serdejson.Marshal(v)
	if err != nil {
		slog.Warn("hostlogin 回應序列化失敗", "error", err)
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
		e = &ports.LcError{Kind: ports.LcUpstream, Message: err.Error(), Cause: err}
	}
	body := e.Body
	switch e.Kind {
	case ports.LcNotFound:
		body = map[string]any{"error": "not_found", "what": e.Message}
	case ports.LcBad:
		body = map[string]any{"error": "bad_request", "message": e.Message}
	case ports.LcUpstream:
		body = map[string]any{"error": "upstream", "message": e.Error()}
	case ports.LcUnavailable:
		retry := int64(10)
		if n, ok := e.Body["retry_after_secs"].(int64); ok {
			retry = n
		}
		w.Header().Set("Retry-After", strconv.FormatInt(max(retry, 1), 10))
	case ports.LcNotFoundValue, ports.LcConflict, ports.LcBadValue, ports.LcUnprocessable, ports.LcForbidden, ports.LcUncommitted:
	}
	if body == nil {
		body = map[string]any{}
	}
	writeJSON(w, e.HTTPStatus(), body)
}
