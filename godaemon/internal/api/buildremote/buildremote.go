package buildremote

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"sync/atomic"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/serdejson"
)

const Group = "build-remote"

type ConfigReader interface {
	Get() (config.Config, error)
}

type Runtime struct {
	Config    ConfigReader
	Files     ports.LocalFS
	DataDir   string
	LocalExec func(ctx context.Context, line string, stdin []byte) (ports.ExecResult, error)
}

var ErrMissingDeps = errors.New("buildremote: Config, Files, DataDir and LocalExec are required")

var current atomic.Pointer[Runtime]

func Configure(rt Runtime) error {
	if rt.Config == nil || rt.Files == nil || rt.DataDir == "" || rt.LocalExec == nil {
		return ErrMissingDeps
	}
	current.Store(&rt)
	return nil
}

func Reset() { current.Store(nil) }

func init() {
	deps.RouteGroup("/api/build/remote", Group, deps.UserAndProxiedBot, serve((*Runtime).settings))
	deps.RouteWrite(http.MethodPost, "/api/build/remote/test", Group, deps.UserAndProxiedBot, serve((*Runtime).test))
	deps.RouteWrite(http.MethodPost, "/api/build/remote/install-toolchain", Group, deps.UserAndProxiedBot, serve((*Runtime).install))
}

func serve(h func(*Runtime, context.Context) (map[string]any, error)) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rt := current.Load()
		if rt == nil {
			deps.Proxy(w, r)
			return
		}
		body, err := h(rt, context.WithoutCancel(r.Context()))
		if err != nil {
			status, message := http.StatusBadGateway, err.Error()
			kind := "upstream"
			var lc *ports.LcError
			if errors.As(err, &lc) && lc.Kind == ports.LcBad {
				status, kind = http.StatusBadRequest, "bad_request"
			}
			write(w, status, map[string]any{"error": kind, "message": message})
			return
		}
		write(w, http.StatusOK, body)
	})
}

func write(w http.ResponseWriter, status int, body map[string]any) {
	raw, err := serdejson.MarshalSorted(body)
	if err != nil {
		slog.Warn("build-remote response was not serialized", "error", err)
		w.WriteHeader(http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = w.Write(raw)
}
