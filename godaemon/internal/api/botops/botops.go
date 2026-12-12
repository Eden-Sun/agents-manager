package botops

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"sync/atomic"
	"unicode/utf8"

	apicore "github.com/Eden-Sun/agents-manager/godaemon/internal/api/core"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/auth"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/intents"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/runners/reconcile"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/runners/relay"
)

const Group = "bot-ops"

var ErrMissingDeps = errors.New("api/botops: every dependency is required")

type ConfigWriter interface {
	UpdateAndProject(ctx context.Context, f func(cfg *config.Config) error) error
}

type Starter interface {
	RunAlive(ctx context.Context, run db.Run) bool
	RestartStart(ctx context.Context, botID ports.BotID, opts ports.StartOpts, fence *ports.HostFence) (ports.RunID, error)
}

type Restarts interface {
	DriveOnce(ctx context.Context, id string) reconcile.Outcome
	RetryLater(id string)
}

type Intents interface {
	Get(ctx context.Context, id string) (*intents.Intent, error)
}

type PaneMover interface {
	MovePaneToOwnTab(ctx context.Context, botID ports.BotID) error
}

type Runtime struct {
	Store  *db.CoreStore
	Tasks  ports.BgTasks
	Locks  ports.BotLock
	Config ConfigWriter
	Emit   func(kind string, payload map[string]any)

	RefuseHandedOff  func(ctx context.Context, botID string) error
	RevokeShare      func(ctx context.Context, botID string) error
	InsertSystemNote func(ctx context.Context, conversationID, text string) error
	RestoreRemote    func(ctx context.Context, botID string)

	Starter  Starter
	Restarts Restarts
	Intents  Intents
	Spawns   *relay.Gate
	Panes    PaneMover
	Files    Files

	LifecycleGate func() error
	RotateGate    func() error
	PaneGate      func() error
	RestoreGate   func() error
}

var current atomic.Pointer[Runtime]

func Configure(rt Runtime) error {
	if rt.Store == nil || rt.Tasks == nil || rt.Locks == nil || rt.Config == nil || rt.Emit == nil ||
		rt.RefuseHandedOff == nil || rt.RevokeShare == nil || rt.InsertSystemNote == nil || rt.RestoreRemote == nil ||
		rt.Starter == nil || rt.Restarts == nil || rt.Intents == nil || rt.Spawns == nil || rt.Panes == nil || !rt.Files.wired() ||
		rt.LifecycleGate == nil || rt.RotateGate == nil || rt.PaneGate == nil || rt.RestoreGate == nil {
		return ErrMissingDeps
	}
	current.Store(&rt)
	return nil
}

func Reset() { current.Store(nil) }

func init() {
	route(http.MethodPost, "/api/bots/{id}/fork", (*Runtime).lifecycleGate, forkBot)
	route(http.MethodPost, "/api/bots/{id}/restore", (*Runtime).restoreGate, restoreBot)
	route(http.MethodPost, "/api/bots/{id}/credential/rotate", (*Runtime).rotateGate, rotateCredential)
	route(http.MethodPost, "/api/bots/{id}/pane/move-to-tab", (*Runtime).paneGate, movePaneToTab)
	route(http.MethodPut, "/api/bots/{id}/role", (*Runtime).roleGate, putRole)
}

func (rt *Runtime) lifecycleGate() error { return rt.LifecycleGate() }
func (rt *Runtime) rotateGate() error    { return rt.RotateGate() }
func (rt *Runtime) paneGate() error      { return rt.PaneGate() }
func (rt *Runtime) restoreGate() error   { return rt.RestoreGate() }

type request struct {
	*http.Request
	id        string
	principal auth.Principal
}

type handler func(ctx context.Context, rt *Runtime, q request) (map[string]any, error)

func route(method, pattern string, gate func(*Runtime) error, h handler) {
	deps.RouteWrite(method, pattern, Group, deps.UserAndBot, wired(gate, serve(h)))
	refuse := wired(gate, func(w http.ResponseWriter, _ *http.Request, _ *Runtime) {
		w.Header().Set("Allow", method)
		w.WriteHeader(http.StatusMethodNotAllowed)
	})
	deps.RouteGroup(pattern, Group, deps.UserAndBot, refuse)
	for _, other := range []string{http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete} {
		if other != method {
			deps.RouteWrite(other, pattern, Group, deps.UserAndBot, refuse)
		}
	}
}

func wired(gate func(*Runtime) error, next func(http.ResponseWriter, *http.Request, *Runtime)) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rt := current.Load()
		if rt == nil || !utf8.ValidString(r.PathValue("id")) {
			deps.Proxy(w, r)
			return
		}
		if err := gate(rt); err != nil {
			slog.Info("bot operation stays on Rust: a dependency is not wired", "path", r.URL.Path, "missing", err)
			deps.Proxy(w, r)
			return
		}
		next(w, r, rt)
	})
}

func serve(h handler) func(http.ResponseWriter, *http.Request, *Runtime) {
	return func(w http.ResponseWriter, r *http.Request, rt *Runtime) {
		p, ok := auth.FromContext(r.Context())
		if !ok {
			apicore.WriteResult(w, nil, forbidden("principal_unknown"))
			return
		}
		out, err := h(r.Context(), rt, request{Request: r, id: r.PathValue("id"), principal: p})
		if apicore.IsUnreadableBody(err) {
			deps.Proxy(w, r)
			return
		}
		apicore.WriteResult(w, out, err)
	}
}

func up(err error) error {
	return &ports.LcError{Kind: ports.LcUpstream, Message: err.Error(), Cause: err}
}

func notFound(what string) error { return &ports.LcError{Kind: ports.LcNotFound, Message: what} }

func conflict(reason string, extra map[string]any) error { return ports.NewLcConflict(reason, extra) }

func forbidden(reason string) error {
	return &ports.LcError{Kind: ports.LcForbidden, Body: map[string]any{"error": "forbidden", "reason": reason}}
}

func read[T any](rt *Runtime, f func(q db.CoreConn) (T, error)) (T, error) {
	var out T
	err := rt.Store.Read(func(q db.CoreConn) error {
		var err error
		out, err = f(q)
		return err
	})
	if err != nil {
		return out, up(err)
	}
	return out, nil
}

func fetch[T db.Record](ctx context.Context, rt *Runtime, id string) (*T, error) {
	return read(rt, func(q db.CoreConn) (*T, error) { return db.Fetch[T](ctx, q, id) })
}

func botRow(ctx context.Context, rt *Runtime, id string) (*db.Bot, error) {
	bot, err := fetch[db.Bot](ctx, rt, id)
	if err != nil {
		return nil, err
	}
	if bot == nil {
		return nil, notFound("bot")
	}
	return bot, nil
}

func scanAll[T any](ctx context.Context, q db.CoreConn, stmt string, args ...any) ([]T, error) {
	rows, err := q.QueryContext(ctx, stmt, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []T
	for rows.Next() {
		var v T
		if err := rows.Scan(&v); err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, rows.Err()
}

func scanRow(ctx context.Context, q db.CoreConn, stmt string, args []any, dst ...any) (bool, error) {
	rows, err := q.QueryContext(ctx, stmt, args...)
	if err != nil {
		return false, err
	}
	defer rows.Close()
	if !rows.Next() {
		return false, rows.Err()
	}
	if err := rows.Scan(dst...); err != nil {
		return false, err
	}
	return true, rows.Err()
}

func projectEntry(cfg *config.Config, projectID string) *config.ProjectCfg {
	for i := range cfg.Projects {
		if id := cfg.Projects[i].ID; id != nil && *id == projectID {
			return &cfg.Projects[i]
		}
	}
	return nil
}

func botIndex(p *config.ProjectCfg, botID string) int {
	for i := range p.Bots {
		if id := p.Bots[i].ID; id != nil && *id == botID {
			return i
		}
	}
	return -1
}
