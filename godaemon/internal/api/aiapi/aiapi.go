package aiapi

import (
	"context"
	"errors"
	"net/http"
	"os"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/api/apierr"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/keyfile"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/localfs"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/rustio"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/serdejson"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/services/ai/balance"
)

const group = "ai-api"

type Runtime struct {
	Official *balance.Official
}

var current atomic.Pointer[Runtime]

func Configure(rt Runtime) { current.Store(&rt) }

func Reset() { current.Store(nil) }

var files ports.LocalFS = localfs.New()

func init() {
	deps.RouteGroup("/api/claude-api/settings", group, deps.UserAndProxiedBot, serve(claudeSettings))
	deps.RouteGroup("/api/claude-api/cap", group, deps.UserOnly, serve(claudeCap))
	deps.RouteGroup("/api/claude-api/balance", group, deps.UserOnly, serve(claudeBalance))
	deps.RouteGroup("/api/openai-api/settings", group, deps.UserOnly, serve(openAISettings))
	deps.RouteGroup("/api/openai-api/balance", group, deps.UserOnly, serve(openAIBalance))
}

var errOnlyRustKnows = errors.New("the answer lives in the Rust process")

type handler func(ctx context.Context, d *deps.Deps, cfg config.Config) (map[string]any, error)

func serve(h handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		d := deps.Current()
		cfg, err := config.Load(d.DataDir)
		if err != nil {
			deps.Proxy(w, r)
			return
		}
		body, err := h(r.Context(), d, cfg)
		if errors.Is(err, errOnlyRustKnows) {
			deps.Proxy(w, r)
			return
		}
		if err != nil {
			fail(w, err)
			return
		}
		raw, err := serdejson.MarshalSorted(body)
		if err != nil {
			fail(w, err)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(raw)
	})
}

func fail(w http.ResponseWriter, err error) {
	var own *apierr.Error
	if !errors.As(err, &own) {
		own = apierr.Upstream(err)
	}
	own.Write(w)
}

func bad(message string) *apierr.Error {
	return &apierr.Error{Status: http.StatusBadRequest, Body: map[string]any{"error": "bad_request", "message": message}}
}

func keyProblem(ctx context.Context, path string) *string {
	_, err := keyfile.Store{Files: files}.ReadKey(ctx, path)
	if err == nil {
		return nil
	}
	text := err.Error()
	var errno syscall.Errno
	switch {
	case path == "":
		text = "key file unreadable: " + rustio.Format(syscall.ENOENT)
	case errors.As(err, &errno):
		text = "key file unreadable: " + rustio.Format(err)
	}
	return &text
}

func consoleRuns(ctx context.Context, enabled bool, stateFile string) bool {
	if !enabled {
		return false
	}
	st, err := files.Stat(ctx, config.ExpandHome(stateFile, os.Getenv("HOME")))
	return err == nil && st.Mode().IsRegular()
}

func source(d *deps.Deps) balance.Source {
	s := balance.Source{DB: d.DB, Files: files, DataDir: d.DataDir, Keys: keyfile.Store{Files: files}, Now: time.Now}
	if rt := current.Load(); rt != nil {
		s.Official = rt.Official
	}
	return s
}

func balanceBody(body map[string]any, err error) (map[string]any, error) {
	var calc balance.CalcError
	switch {
	case errors.Is(err, balance.ErrBadAnchor), errors.Is(err, balance.ErrNoOfficial):
		return nil, errOnlyRustKnows
	case errors.As(err, &calc):
		return nil, bad(calc.Error())
	case err != nil:
		return nil, err
	}
	body["console"] = map[string]any{"status": "not_configured"}
	return body, nil
}

func claudeBalance(ctx context.Context, d *deps.Deps, cfg config.Config) (map[string]any, error) {
	c := cfg.ClaudeAPI
	if consoleRuns(ctx, c.ConsoleBalanceEnabled, c.ConsoleStateFile) {
		return nil, errOnlyRustKnows
	}
	return balanceBody(source(d).Claude(ctx, c))
}

func openAIBalance(ctx context.Context, d *deps.Deps, cfg config.Config) (map[string]any, error) {
	c := cfg.OpenAIAPI
	if consoleRuns(ctx, c.Enabled && c.ConsoleBalanceEnabled, c.ConsoleStateFile) {
		return nil, errOnlyRustKnows
	}
	return balanceBody(source(d).OpenAI(ctx, c))
}
