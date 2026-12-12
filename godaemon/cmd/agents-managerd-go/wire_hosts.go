package main

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"sync/atomic"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/api/cclass"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/eventbus"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/extaccess"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/hostauth"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/hosts"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/hosts/hostloops"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/hostwire"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/preview"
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

type replayConfigReader struct{ config.StoreReader }

func (replayConfigReader) PortMode() ports.Mode { return ports.ModeReplay }

func (d *denyPort) Dump(context.Context, ports.HostID) (string, error) {
	return "", d.refuse("pane probe dump")
}

func (d *denyPort) ShellTree(context.Context, ports.HostID, int32) (string, error) {
	return "", d.refuse("pane probe shell tree")
}

func (d *denyPort) ListenPorts(context.Context, ports.HostID, []int32) ([]uint16, bool, error) {
	return nil, false, d.refuse("pane probe listen ports")
}

func shadowConfigPath(c *core) (string, error) {
	path := filepath.Join(c.shadowRoot, "config.toml")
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
	path, err := shadowConfigPath(c)
	if err != nil {
		return fmt.Errorf("shadow config: %w", err)
	}
	store, err := config.OpenShadowStore(ctx, path, c.rt.LocalFS)
	if err != nil {
		return err
	}
	cfg, err := store.Get()
	if err != nil {
		return err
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
	conns, err := wireHostConns(c, auth, cache, detector)
	if err != nil {
		return err
	}
	link := &hostwire.LocalLink{Local: conns.hooks.LocalHerdrConnected, Remote: conns.mgr}
	sessions := &hostwire.Sessions{
		Store: c.store, Auth: auth, Conns: link,
		LocalSession: cfg.Server.HerdrSession, DefaultConnected: new(atomic.Bool),
	}
	external := extaccess.New(extaccess.Deps{
		Config: store,
		Port:   c.opts.port,
		Listen: func(context.Context, netip.AddrPort, bool) (net.Listener, error) {
			return nil, c.deny.refuse("對外 listener")
		},
		Interfaces:  func() ([]netip.Addr, error) { return nil, c.deny.refuse("列網路介面") },
		PreviewPort: func() uint16 { return preview.DefaultProxyPort },
		PreviewLoopback: func(context.Context, uint16) bool {
			_ = c.deny.refuse(previewLoopbackRefusal)
			return false
		},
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
	c.rt.ConfigProjection = projection.Port{Service: project, Mode: ports.ModeReplay}
	c.hosts.changes = c.hostChangeViews(hostwire.HostChanges{
		Auth: auth, Conns: link, Tools: c.hosts.tools, Herdr: conns.mgr.VersionSummary,
		Emit:         func(ctx context.Context, kind string, payload any) error { return c.bus.Emit(ctx, kind, payload) },
		DaemonStatus: c.emitDaemonStatus, LiveBots: events.Store{S: c.store}.LiveBotsOnHost, BotStatus: botStatusEmitter{c}.EmitBotStatus,
	})
	c.hosts.recheck = hostwire.IdentityRecheck{
		Deps: tools.Deps{
			Exec: c.deny, Auth: auth, Cache: c.hosts.tools, Now: db.Now,
			Config: identities,
		},
		HostChanged: hostEvents{c}.HostChanged,
		LoggedIn:    c.identityLoggedIn,
		ClearPrompt: func(host, identity string) { c.lcTurn.loginNeed.Clear(host, identity) },
	}

	conns.peers.Identities = identities
	conns.peers.Events = func() hostloops.HostEvents { return hostEvents{c} }

	c.rt.ConfigReader = replayConfigReader{config.StoreReader{Store: store}}
	c.rt.HostRuntime = hostwire.Runtime{Mode: ports.ModeReplay, Sessions: sessions}
	c.rt.DaemonConnection = hostwire.Connection{Mode: ports.ModeReplay, Sessions: sessions}
	c.rt.KindProbe = hostwire.KindProbe{Mode: ports.ModeReplay, Auth: auth, Exec: c.deny}
	panes := hostwire.PaneReader{Mode: ports.ModeReplay, Sessions: sessions, Herdr: c.rt.HerdrPort}
	c.rt.RunPaneReader = panes
	c.rt.StyledPaneReader = panes
	c.rt.PaneProbe = c.deny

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
	c.assignHostEvents()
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

func (c *core) assignHostEvents() {
	in := &c.events.in
	in.Hosts = func(context.Context) []events.TitleHost {
		links, err := c.hosts.sessions.Links()
		if err != nil {
			slog.Warn("host links unreadable; no host this round", "error", err)
			return nil
		}
		out := make([]events.TitleHost, len(links))
		for i, l := range links {
			out[i] = events.TitleHost{Name: l.Name, Local: l.Name == hosts.LocalHost, Connected: l.Connected}
		}
		return out
	}
	in.HostFence = func(ctx context.Context, host string) (ports.HostFence, bool) {
		fence, err := c.hosts.auth.Fence(ctx, host)
		if err != nil || fence == nil {
			return ports.HostFence{}, false
		}
		return *fence, true
	}
	in.ClaudeIdentities = func(_ context.Context, host string) []string {
		seen, known := c.hosts.tools.Snapshot(host)
		var out []string
		for _, id := range tools.IdentitiesForHost(c.configIdentities(), host, seen.ShellIdentities, known) {
			if id.Kind == "claude" {
				out = append(out, id.Name)
			}
		}
		return out
	}
	in.HostTools = c.hosts.tools.Snapshot
	in.HerdrServerVersion = func(_ context.Context, host string) (string, bool) {
		st, _ := c.hosts.link.StatusOf(host)
		client := c.hosts.conns.mgr.Client(host)
		if !st.Connected || client == nil {
			return "", false
		}
		pong, ok := client.LastPong()
		return pong.Version, ok
	}
	in.AutoUpdateKinds = func(ctx context.Context) []string {
		cfg, err := c.hosts.cfg.Fresh(ctx)
		if err != nil {
			slog.Warn("auto update kinds unreadable; updating nothing this round", "error", err)
			return nil
		}
		return cfg.Updates.Auto
	}
	c.events.status.Flags = apiSendNowFlags{c}
	c.events.recovery.Authority = c.hosts.auth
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
	return hostEventInputs{
		Sessions:    hostwire.EventSessions{Sessions: h.sessions},
		Restart:     cclassRestarts{h.cclass},
		MainSession: func() string { return h.sessions.LocalSession },
		MainConnected: func(ctx context.Context, up bool) {
			h.conns.hooks.SetLocalHerdrConnected(up)
			c.emitDaemonStatus(ctx)
		},
		RefreshHerdrVersion: func(ctx context.Context, host string) {
			slog.Debug("herdr version refresh skipped: replay mode has no herdr connection", "host", host)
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
