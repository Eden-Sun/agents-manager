package main

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"sync/atomic"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/api/cclass"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/configcheck"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/eventbus"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/extaccess"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/hostauth"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/hosts"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/hosts/hostloops"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/hostwire"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/projection"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/runners/events"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/runners/paneidentity"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisor/health"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/tools"
)

const previewLoopbackRefusal = "預覽 loopback listener"

type hostsWiring struct {
	cfg      *config.Store
	auth     *hostauth.Manager
	tools    *tools.Cache
	sessions *hostwire.Sessions
	external *extaccess.Access
	project  *projection.Service
	link     *hostwire.LocalLink
	conns    *hostConns
	cclass   *cclass.Runtime

	previewHandler   func(port uint16) http.Handler
	restrictPreviews func(ctx context.Context)
	changes          hostwire.HostChanges
	recheck          hostwire.IdentityRecheck
	authority        hostwire.Authority
	guards           *hostwire.GuardPending
	identities       hostwire.Identities
	paneProbes       *paneidentity.Probes
}

type modeConfigReader struct {
	config.StoreReader
	mode ports.Mode
}

func (p modeConfigReader) PortMode() ports.Mode { return p.mode }

func (c *core) configPath() string {
	if c.opts.live {
		return config.PathIn(c.opts.configDir)
	}
	return config.PathIn(c.shadowRoot)
}

func shadowConfigPath(c *core) (string, error) {
	if c.opts.live || c.shadowDir == nil || c.shadowRoot == "" || c.shadowDir.Name() != c.shadowRoot {
		return "", errors.New("shadow config requires an isolated shadow directory")
	}
	path := c.configPath()
	if _, err := os.Stat(path); err == nil || !errors.Is(err, fs.ErrNotExist) {
		return path, err
	}
	live, err := os.ReadFile(filepath.Join(c.opts.dataDir, "config.toml"))
	if errors.Is(err, fs.ErrNotExist) {
		return path, nil
	} else if err != nil {
		return "", err
	}
	return path, c.rt.LocalFS.WriteFileAtomic(context.Background(), path, live, 0o600)
}

func wireHosts(c *core) error {
	ctx := context.Background()
	path := c.configPath()
	open := config.OpenLiveStore
	if !c.opts.live {
		var err error
		path, err = shadowConfigPath(c)
		if err != nil {
			return fmt.Errorf("shadow config: %w", err)
		}
		open = config.OpenShadowStore
	}
	store, err := open(ctx, path, c.rt.LocalFS)
	if err != nil {
		return err
	}
	store.SetHooks(configcheck.Hooks{FS: c.rt.LocalFS})
	cfg, err := store.Get()
	if err != nil {
		return err
	}
	if c.opts.live {
		dir, err := liveRoot(c.opts.configDir, cfg)
		if err != nil {
			return err
		}
		if dir != c.dataRoot() {
			return fmt.Errorf("live data directory changed during startup")
		}
	}
	identities := func(context.Context) []tools.Identity {
		cfg, err := store.Get()
		if err != nil {
			return nil
		}
		return cfg.Identities
	}
	home, _ := os.UserHomeDir()
	guards := &hostwire.GuardPending{}
	auth := hostauth.New(home, hostauth.Hooks{})
	auth.SetExec(c.rt.HostExec)
	cache := tools.NewCache()
	detector, err := wireHostBaseline(c, auth, cache, store)
	if err != nil {
		return err
	}
	conns, err := wireHostConns(c, auth, cache, detector, cfg.Server.HerdrSession)
	if err != nil {
		return err
	}
	link := &hostwire.LocalLink{Local: conns.hooks.LocalHerdrConnected, Remote: conns.mgr}
	sessions := &hostwire.Sessions{
		Store: c.store, Auth: auth, Conns: link,
		LocalSession: cfg.Server.HerdrSession, DefaultConnected: new(atomic.Bool),
	}
	external := extaccess.New(extaccess.Deps{
		Config:                store,
		Port:                  c.opts.port,
		Listen:                c.outbound.listen,
		Interfaces:            c.outbound.interfaces,
		PreviewPort:           func() uint16 { return c.previewCfg(c.lifetime()).Port() },
		PreviewLoopback:       c.outbound.previewLoopback,
		Handler:               func(port uint16) http.Handler { return c.hosts.previewHandler(port) },
		RestrictLocalPreviews: func(ctx context.Context) { c.hosts.restrictPreviews(ctx) },
		Shutdown:              c.lifetime(),
	}, false)
	project := &projection.Service{Config: store, Store: c.store, Owned: hostwire.SupervisorOwned{Store: c.store}}
	c.hosts = hostsWiring{cfg: store, auth: auth, tools: cache, sessions: sessions, external: external, project: project, link: link, conns: conns,
		previewHandler:   func(uint16) http.Handler { return http.NotFoundHandler() },
		restrictPreviews: func(context.Context) {},
		authority:        hostwire.Authority{Manager: auth, Conns: link},
		guards:           guards,
		paneProbes:       paneidentity.NewProbes(),
	}
	c.hosts.identities = hostwire.Identities{Tools: c.hosts.tools, Config: func() ([]tools.Identity, error) {
		cfg, err := store.Get()
		return cfg.Identities, err
	}}
	c.rt.ConfigProjection = projection.Port{Service: project, Mode: c.rt.Mode}
	c.hosts.changes = c.hostChangeViews(hostwire.HostChanges{
		Auth: auth, Conns: link, Tools: c.hosts.tools, Herdr: conns.mgr.VersionSummary,
		Emit:         func(ctx context.Context, kind string, payload any) error { return c.bus.Emit(ctx, kind, payload) },
		DaemonStatus: c.emitDaemonStatus, LiveBots: events.Store{S: c.store}.LiveBotsOnHost, BotStatus: botStatusEmitter{c}.EmitBotStatus,
	})
	c.hosts.recheck = hostwire.IdentityRecheck{
		Deps: tools.Deps{
			Exec: tools.RemotePathExec{HostExecPort: c.rt.HostExec, Resolve: auth.Resolve}, Auth: auth, Cache: c.hosts.tools, Now: db.Now,
			Config: identities,
		},
		HostChanged: hostEvents{c}.HostChanged,
		LoggedIn:    c.identityLoggedIn,
		ClearPrompt: func(host, identity string) { c.lcTurn.loginNeed.Clear(host, identity) },
	}

	conns.peers.Identities = identities
	conns.peers.Events = func() hostloops.HostEvents { return hostEvents{c} }

	c.rt.ConfigReader = modeConfigReader{config.StoreReader{Store: store}, c.rt.Mode}
	c.rt.HostRuntime = hostwire.Runtime{Mode: c.rt.Mode, Sessions: sessions}
	c.rt.DaemonConnection = hostwire.Connection{Mode: c.rt.Mode, Sessions: sessions}
	c.rt.KindProbe = hostwire.KindProbe{Mode: c.rt.Mode, Auth: auth, Exec: c.rt.HostExec}
	c.wireHostPorts()
	panes := hostwire.PaneReader{Mode: c.rt.Mode, Sessions: sessions, Herdr: c.rt.HerdrPort}
	c.rt.RunPaneReader = panes
	c.rt.StyledPaneReader = panes

	c.hosts.cclass = &cclass.Runtime{
		Store:      c.store,
		Config:     store,
		Projection: c.rt.ConfigProjection,
		Emit: func(kind string, payload map[string]any) {
			if err := c.bus.Emit(context.Background(), kind, payload); err != nil {
				slog.Warn("event not emitted", "kind", kind, "error", err)
			}
		},
		External:   external,
		Now:        time.Now,
		Background: c.lifetime(),
	}
	cclass.Configure(*c.hosts.cclass)
	c.onShutdown = append(c.onShutdown, cclass.Reset)

	c.recover = append(c.recover,
		step{order: 10, name: "external-access-start", run: func(ctx context.Context) error {
			external.Start(ctx, false)
			return nil
		}},
		step{order: 80, name: "hosts-apply-config", run: func(context.Context) error {
			cfg, err := store.Get()
			if err != nil {
				return err
			}
			conns.mgr.Apply(hostwire.HostCfgs(cfg.Hosts))
			return nil
		}},
	)
	return nil
}

type hostEventInputs struct {
	Sessions            hostwire.EventSessions
	Restart             cclassRestarts
	MainSession         func() string
	MainConnected       func(ctx context.Context, up bool)
	RefreshHerdrVersion func(ctx context.Context, host string)
}

func (c *core) hostEventInputs() hostEventInputs {
	h := c.hosts
	sessions := hostwire.EventSessions{Sessions: h.sessions}
	if c.rt.Mode == ports.ModeLive {
		sessions.Clients = func(_ context.Context, host, session string) (events.Client, bool) {
			client, ok := c.outbound.herdrRoutes.SessionClient(host, session)
			if !ok || client == nil {
				return nil, false
			}
			return events.HerdrClient{C: client}, true
		}
	}
	return hostEventInputs{
		Sessions:    sessions,
		Restart:     cclassRestarts{h.cclass},
		MainSession: func() string { return h.sessions.LocalSession },
		MainConnected: func(ctx context.Context, up bool) {
			h.conns.hooks.SetLocalHerdrConnected(up)
			c.emitDaemonStatus(ctx)
		},
		RefreshHerdrVersion: func(ctx context.Context, host string) {
			if c.rt.Mode != ports.ModeLive {
				slog.Debug("herdr version refresh skipped: replay mode has no herdr connection", "host", host)
				return
			}
			c.refreshHerdrVersion(ctx, host)
		},
	}
}

func (c *core) emitDaemonStatus(ctx context.Context) {
	if err := c.bus.Emit(ctx, eventbus.KindDaemonStatus, c.hosts.sessions.DaemonStatus()); err != nil {
		slog.Warn("daemon_status not emitted", "error", err)
	}
}

type cclassRestarts struct{ rt *cclass.Runtime }

func (r cclassRestarts) Schedule(bot string) { cclass.Schedule(r.rt, bot) }

func (c *core) hostLinks(context.Context) ([]health.HostLink, error) {
	links, err := c.hosts.sessions.Links()
	if err != nil {
		return nil, err
	}
	out := make([]health.HostLink, len(links))
	for i, l := range links {
		out[i] = health.HostLink{Name: l.Name, Connected: l.Connected}
	}
	return out, nil
}

func (c *core) guardPending(context.Context) ([]health.GuardPending, error) {
	if c.hosts.guards == nil {
		return nil, hostwire.ErrNotWired
	}
	var out []health.GuardPending
	for _, p := range c.hosts.guards.Snapshot() {
		out = append(out, health.GuardPending{Host: p.Host, BotID: p.BotID, BotName: p.BotName, Kind: p.Kind, RunID: p.RunID})
	}
	return out, nil
}

type hostEvents struct{ c *core }

func (e hostEvents) IsSharedHost(_ context.Context, host string) bool {
	cfg, err := e.c.hosts.cfg.Get()
	if err != nil {
		slog.Warn("shared host flag unreadable", "host", host, "error", err)
		return false
	}
	return hosts.FlaggedIn(hostwire.HostCfgs(cfg.Hosts), host)
}

func (e hostEvents) HostChanged(ctx context.Context, fence ports.HostFence) {
	e.c.hosts.paneProbes.ResetHost(fence.HostID)
	e.c.hosts.changes.HostChanged(ctx, fence)
}

func (e hostEvents) BaselineDetected(ctx context.Context, host string, fence ports.HostFence, checkedAt string) {
	e.c.hostSvc.baseline.AfterDetect(ctx, host, fence, checkedAt)
}

func (e hostEvents) ForgetHostObservations(ctx context.Context, host string) {
	e.c.hosts.paneProbes.ResetHost(host)
	e.c.hosts.tools.Forget(host)
	e.c.hostSvc.baselines.Forget(host)
	e.c.sup.w.Incidents.SetRemoteShimStale(host, nil)
	e.c.hosts.guards.SetHost(host, nil)
	e.c.forgetHostServices(ctx, host)
	e.c.lcTurn.loginNeed.ForgetHost(host)
	e.c.projects.forgetHost(ctx, host)
}

func (e hostEvents) HostRemoved(ctx context.Context, host string) {
	e.ForgetHostObservations(ctx, host)
	if err := e.c.bus.Emit(ctx, eventbus.KindHostChanged, map[string]any{"name": host, "connected": false, "error": "removed"}); err != nil {
		slog.Warn("host_changed not emitted", "host", host, "error", err)
	}
	e.c.emitDaemonStatus(ctx)
}

var _ hostloops.HostEvents = hostEvents{}
