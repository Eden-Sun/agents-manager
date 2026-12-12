package main

import (
	"context"
	"log/slog"
	"net/http"
	"runtime"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/access"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/extaccess"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/hosts"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/server"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/webui"
)

const externalRefreshLoopName = "external-access-refresh"

func (c *core) startExternalAccess(ctx context.Context, store *config.Store, external *extaccess.Access) error {
	if c.rt.Mode != ports.ModeLive {
		external.Start(ctx, false)
		return nil
	}
	desired, err := extaccess.InitializeConfig(ctx, store, c.opts.existingInstall, runtime.GOOS == "windows", c.opts.exe)
	if err != nil {
		return err
	}
	external.Start(ctx, desired)
	return nil
}

func (c *core) wireExternalRefresh(external *extaccess.Access) {
	if c.rt.Mode == ports.ModeLive {
		c.loops = append(c.loops, loop{name: externalRefreshLoopName, restartable: true, run: external.RefreshLoop})
	}
}

func (c *core) eventRefreshHerdrVersion(ctx context.Context, host string) {
	if c.rt.Mode != ports.ModeLive {
		slog.Debug("herdr version refresh skipped: replay mode has no herdr connection", "host", host)
		return
	}
	c.refreshHerdrVersion(ctx, host)
}

func (c *core) probeLocalHerdr(ctx context.Context) {
	if c.rt.Mode != ports.ModeLive || c.hosts.conns == nil || c.hosts.conns.mgr == nil {
		return
	}
	c.hosts.conns.mgr.Reconnect(ctx, hosts.LocalHost)
}

func (c *core) rebaseActiveRunHostEpochs(ctx context.Context, cfgs []hosts.HostCfg) {
	if c.rt.Mode != ports.ModeLive || c.store == nil {
		return
	}
	for _, h := range cfgs {
		if h.Name == hosts.LocalHost {
			continue
		}
		epoch := hosts.TargetEpoch(h)
		var affected int64
		err := c.store.Write(ctx, func(q db.CoreConn) error {
			res, err := q.ExecContext(ctx, "UPDATE runs SET host_generation = ? WHERE host = ? AND state IN ('starting','running','stopping') AND host_generation IS NOT NULL", epoch, h.Name)
			if err != nil {
				return err
			}
			affected, _ = res.RowsAffected()
			return nil
		})
		switch {
		case err != nil:
			slog.Warn("could not rebase active run host fingerprints", "host", h.Name, "error", err)
		case affected > 0:
			slog.Info("rebased active runs onto the host target fingerprint", "host", h.Name, "n", affected)
		}
	}
}

func (c *core) externalPortHandler(port uint16) http.Handler {
	if port == c.opts.port {
		return c.externalManagementHandler()
	}
	return c.hosts.previewHandler(port)
}

func (c *core) externalManagementHandler() http.Handler {
	if c.rt.Mode != ports.ModeLive {
		return http.NotFoundHandler()
	}
	web, err := webui.FS()
	if err != nil {
		return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			http.Error(w, err.Error(), http.StatusInternalServerError)
		})
	}
	fallback := http.NotFoundHandler()
	guard := access.Guard(access.FromEnv(func() access.State {
		if c.hosts.external.Enabled() {
			return access.Enabled
		}
		return access.Disabled
	}, fallback))
	inner := deps.MarkServed(guard(c.hosts.external.Guard(server.Standalone(web, shadowFallback(fallback), func(*http.Request) bool { return true }))))
	return observeLiveStop(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !c.state.Startup.IsReady() && r.Method != http.MethodGet && r.Method != http.MethodHead {
			w.Header().Set("Content-Type", "application/json")
			w.Header().Set("Retry-After", "1")
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = w.Write([]byte(shadowStartingBody))
			return
		}
		inner.ServeHTTP(w, r)
	}))
}
