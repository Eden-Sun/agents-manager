package hostidentity

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"sync/atomic"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/api/axumbody"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/api/axumjson"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/auth"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/configcheck"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/hostauth"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/projection"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/quota"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/runners/identitysync"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/serdejson"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/tools"
)

const Group = "hostidentity"

var ErrMissingDeps = errors.New("hostidentity: every dependency is required")

type Config interface {
	Get() (config.Config, error)
}

type Projection interface {
	UpdateAndProject(ctx context.Context, f func(cfg *config.Config) error) error
}

type Hosts interface {
	Names() []string
	Fence(ctx context.Context, host ports.HostID) (*ports.HostFence, error)
	Home(ctx context.Context, fence ports.HostFence) (string, error)
}

type Quotas interface {
	Get(key string) (quota.Quota, bool)
	Forget(key string)
}

var (
	_ Projection = (*projection.Service)(nil)
	_ Hosts      = (*hostauth.Manager)(nil)
	_ Quotas     = (*quota.Store)(nil)
)

type Runtime struct {
	Store          *db.CoreStore
	Config         Config
	Projection     Projection
	Hosts          Hosts
	Exec           ports.HostExecPort
	Tools          *tools.Cache
	Quotas         Quotas
	ForgetModels   func(identity string)
	FleetOperators func(ctx context.Context) []string
	Emit           func(ctx context.Context, kind string, payload map[string]any)
	SpawnDetect    func(host string)
	Sync           *identitysync.Service
}

func (rt Runtime) missing() bool {
	return rt.Store == nil || rt.Config == nil || rt.Projection == nil || rt.Hosts == nil || rt.Exec == nil || rt.Tools == nil ||
		rt.Quotas == nil || rt.ForgetModels == nil || rt.FleetOperators == nil || rt.Emit == nil || rt.SpawnDetect == nil || rt.Sync == nil
}

var current atomic.Pointer[Runtime]

func Configure(rt Runtime) error {
	if rt.missing() {
		return ErrMissingDeps
	}
	current.Store(&rt)
	return nil
}

func Reset() { current.Store(nil) }

func init() {
	deps.RouteWrite(http.MethodPost, "/api/identities", Group, deps.UserAndBot, serve((*Runtime).createIdentity))
	deps.RouteWrite(http.MethodDelete, "/api/identities/{name}", Group, deps.UserAndBot, serve((*Runtime).deleteIdentity))
	deps.RouteGroup("/api/hosts/{name}/identities/sync-plan", Group, deps.UserOnly, serve((*Runtime).syncPlan))
	deps.RouteWrite(http.MethodPost, "/api/hosts/{name}/identities/sync", Group, deps.UserOnly, serve((*Runtime).applySync))
}

type handler func(rt *Runtime, ctx context.Context, r *http.Request, p auth.Principal) (map[string]any, error)

func serve(h handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rt := current.Load()
		if rt == nil {
			deps.Proxy(w, r)
			return
		}
		p, ok := auth.FromContext(r.Context())
		if !ok {
			writeErr(w, forbidden("principal_unknown"))
			return
		}
		var caller *string
		if p.Kind == auth.Bot {
			caller = &p.BotID
		}
		ctx := configcheck.WithHTTPCaller(r.Context(), configcheck.DescribeRequest(r, caller, nil))
		out, err := h(rt, ctx, r, p)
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

func forbidden(reason string) *ports.LcError {
	return &ports.LcError{Kind: ports.LcForbidden, Body: map[string]any{"error": "forbidden", "reason": reason}}
}

func bad(message string) *ports.LcError {
	return &ports.LcError{Kind: ports.LcBad, Message: message}
}

func upstream(err error) *ports.LcError {
	return &ports.LcError{Kind: ports.LcUpstream, Message: err.Error()}
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	raw, err := serdejson.Marshal(v)
	if err != nil {
		slog.Warn("hostidentity 回應序列化失敗", "error", err)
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
		lc = upstream(err)
	}
	switch lc.Kind {
	case ports.LcBad:
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "bad_request", "message": lc.Message})
	case ports.LcUpstream:
		writeJSON(w, http.StatusBadGateway, map[string]any{"error": "upstream", "message": lc.Message})
	case ports.LcNotFound, ports.LcNotFoundValue, ports.LcConflict, ports.LcBadValue, ports.LcUnprocessable, ports.LcForbidden, ports.LcUnavailable, ports.LcUncommitted:
		fallthrough
	default:
		writeJSON(w, lc.HTTPStatus(), lc.Body)
	}
}
