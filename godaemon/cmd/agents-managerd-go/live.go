package main

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/access"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/auth"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/localfs"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/projection"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/server"
)

func livePort(dir string) (int, error) {
	cfg, err := config.Load(dir)
	if err != nil {
		return 0, err
	}
	_, port, err := net.SplitHostPort(cfg.Server.Listen)
	if err != nil {
		return 0, err
	}
	return strconv.Atoi(port)
}

func liveRoot(dir string, cfg config.Config) (string, error) {
	root := dir
	if cfg.Server.DataDir != nil {
		var err error
		root, err = resolveConfiguredDataDir(dir, strings.TrimSpace(*cfg.Server.DataDir))
		if err != nil {
			return "", err
		}
	}
	if env := os.Getenv("AM_DATA_DIR"); env != "" {
		real, err := filepath.EvalSymlinks(env)
		if err != nil {
			return "", err
		}
		real, err = filepath.Abs(real)
		if err != nil || !pathsEqual(real, root) {
			return "", errors.New("AM_DATA_DIR conflicts with live data directory")
		}
	}
	return root, nil
}

func pathsEqual(a, b string) bool {
	if strings.EqualFold(filepath.Clean(a), filepath.Clean(b)) {
		return true
	}
	sa, errA := os.Stat(a)
	sb, errB := os.Stat(b)
	return errA == nil && errB == nil && os.SameFile(sa, sb)
}

func newLiveCore(opts options) (*core, error) {
	if opts.dataDir == "" {
		return nil, errors.New("empty live config directory")
	}
	if err := os.MkdirAll(opts.dataDir, 0o755); err != nil {
		return nil, err
	}
	dir, err := filepath.EvalSymlinks(opts.dataDir)
	if err != nil {
		return nil, err
	}
	opts.dataDir, err = filepath.Abs(dir)
	if err != nil {
		return nil, err
	}
	cfgInfo, err := os.Stat(config.PathIn(opts.dataDir))
	fresh := errors.Is(err, fs.ErrNotExist)
	if err != nil && !fresh {
		return nil, err
	}
	if fresh {
		if err := config.CreateDefaultIfMissing(context.Background(), config.PathIn(opts.dataDir), localfs.New()); err != nil {
			return nil, err
		}
	}
	cfg, err := config.Load(opts.dataDir)
	if err != nil {
		return nil, err
	}
	root, err := liveRoot(opts.dataDir, cfg)
	if err != nil {
		return nil, err
	}
	instance, _, err := instanceSlug(root)
	if err != nil {
		return nil, err
	}
	opts.existingInstall = !fresh && cfgInfo.Mode().IsRegular() && (isRegularFile(db.Path(root)) || isRegularFile(filepath.Join(root, "ui-token")))
	conn, store, release, err := db.OpenLiveCore(root)
	if err != nil {
		return nil, err
	}
	opts.configDir, opts.dataDir = opts.dataDir, root
	c := assembleCore(opts, instance, conn, store)
	c.closeLive = release
	return c, nil
}

func isRegularFile(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.Mode().IsRegular()
}

func (c *core) openLiveAPI() error {
	dir := c.dataRoot()
	path := filepath.Join(dir, "ui-token")
	raw, err := os.ReadFile(path)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	if strings.TrimSpace(string(raw)) == "" {
		if err := c.rt.LocalFS.WriteFileAtomic(context.Background(), path, []byte(projection.NewToken()), 0600); err != nil {
			return err
		}
	} else if err := os.Chmod(path, 0600); err != nil {
		return err
	}
	token, err := auth.NewFileToken(path)
	if err != nil {
		return fmt.Errorf("live UI: %w", err)
	}
	deps.SetEmitter(nil)
	deps.Configure(deps.Deps{
		DB: c.conn, LiveStore: c.store, DataDir: dir, UIToken: token,
		ServiceTokens:  auth.ServiceTokenSources(dir, serviceTokenIDs...),
		FleetOperators: c.fleetOperators, Standalone: true, Live: true, Upstream: newUnhandledInGo(),
	})
	c.onShutdown = append(c.onShutdown, func() { liveWS.Store(nil); deps.SetEmitter(nil); deps.Reset() })
	c.serveRemoteDirs()
	c.serveBuildSlots()
	c.recover = append(c.recover, step{order: -1, name: "project-config", run: func(ctx context.Context) error {
		return c.hosts.project.ProjectAtStartup(ctx, projection.BulkDeleteAllowedByEnv())
	}})
	return nil
}

func (c *core) liveHandler(web fs.FS) http.Handler {
	fallback := http.NotFoundHandler()
	guard := access.Guard(access.FromEnv(func() access.State {
		if c.hosts.external.Enabled() {
			return access.Enabled
		}
		return access.Disabled
	}, fallback))
	h := deps.MarkServed(guard(server.Standalone(web, fallback, func(*http.Request) bool { return true })))
	return observeLiveStop(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !c.state.Startup.IsReady() && r.Method != http.MethodGet && r.Method != http.MethodHead {
			w.Header().Set("Content-Type", "application/json")
			w.Header().Set("Retry-After", "1")
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = w.Write([]byte(shadowStartingBody))
			return
		}
		h.ServeHTTP(w, r)
	}))
}
