package hostchain

import (
	"context"
	"errors"
	"net/http"
	"sync/atomic"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/runners/agyinstall"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/runners/updatechain"
)

const Group = "hostchain"

type AgyInstaller interface {
	Install(ctx context.Context, host string) (agyinstall.Installed, error)
}

type Chains interface {
	Start(ctx context.Context, h http.Header, installs []updatechain.InstallIn) (map[string]any, error)
}

type Restarter interface {
	Spawn(ctx context.Context) (map[string]any, error)
}

type Runtime struct {
	Agy           AgyInstaller
	Chains        Chains
	Bulk          Restarter
	ClearAttempt  func(ctx context.Context, host, kind string)
	NoteInstalled func(ctx context.Context, kind, host, version string)
	RestartGaps   func() []string
}

func wired(rt *Runtime) bool { return rt != nil }

func restartable(rt *Runtime) bool {
	return rt != nil && (rt.RestartGaps == nil || len(rt.RestartGaps()) == 0)
}

var current atomic.Pointer[Runtime]

var ErrMissingDeps = errors.New("hostchain: every dependency is required")

func Configure(rt Runtime) error {
	if rt.Agy == nil || rt.Chains == nil || rt.Bulk == nil || rt.ClearAttempt == nil || rt.NoteInstalled == nil {
		return ErrMissingDeps
	}
	current.Store(&rt)
	return nil
}

func Reset() { current.Store(nil) }

func init() {
	deps.RouteWrite(http.MethodPost, "/api/hosts/{name}/agy/install", Group, deps.UserOnly, serve(wired, postAgyInstall))
	deps.RouteWrite(http.MethodPost, "/api/update-chain", Group, deps.UserAndBot, serve(restartable, postUpdateChain))
	deps.RouteWrite(http.MethodPost, "/api/bots/restart-idle", Group, deps.UserAndBot, serve(restartable, postRestartIdle))
	for _, method := range []string{http.MethodPatch, http.MethodDelete} {
		deps.RouteWrite(method, "/api/bots/restart-idle", Group, deps.UserAndBot, http.HandlerFunc(restartIdlePostOnly))
	}
}
