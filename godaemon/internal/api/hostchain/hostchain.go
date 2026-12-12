package hostchain

import (
	"context"
	"errors"
	"net/http"
	"sync/atomic"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/runners/agyinstall"
)

const Group = "hostchain"

type AgyInstaller interface {
	Install(ctx context.Context, host string) (agyinstall.Installed, error)
}

type Runtime struct {
	Agy           AgyInstaller
	ClearAttempt  func(ctx context.Context, host, kind string)
	NoteInstalled func(ctx context.Context, kind, host, version string)
}

var current atomic.Pointer[Runtime]

var ErrMissingDeps = errors.New("hostchain: every dependency is required")

func Configure(rt Runtime) error {
	if rt.Agy == nil || rt.ClearAttempt == nil || rt.NoteInstalled == nil {
		return ErrMissingDeps
	}
	current.Store(&rt)
	return nil
}

func Reset() { current.Store(nil) }

func init() {
	deps.RouteWrite(http.MethodPost, "/api/hosts/{name}/agy/install", Group, deps.UserOnly, serve(postAgyInstall))
}
