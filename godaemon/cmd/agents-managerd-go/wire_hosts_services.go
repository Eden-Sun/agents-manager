package main

import (
	"context"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/api/cclass"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/api/hostcrud"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/api/hostgh"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/api/hostlogin"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/herdr"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/herdrport"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/hostbaseline"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/hosts/baseline"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/hostwire"
	lcrunwire "github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/runwire"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/panelive"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/quotaagy"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/runners/ghauth"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/runners/hostshell"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/runners/identitykind"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/runners/identitylogin"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/runners/loginassist"
	rq "github.com/Eden-Sun/agents-manager/godaemon/internal/runners/quota"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/runners/reconcile"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/runners/shellidentity"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/runners/shimrefresh"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/runners/toolinstall"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/shellstream"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/spawnhints"
)

type hostServicesWiring struct {
	baselines *baseline.Cache
	baseline  *hostbaseline.Service
	agyErrors *quotaagy.ProbeErrors

	clients   *herdrport.Hosts
	live      *panelive.Cache
	side      *reconcile.Side
	panes     *reconcile.Panes
	bulk      *reconcile.Bulk
	shells    *hostshell.Service
	hub       *shellstream.Hub
	assist    *loginassist.Assist
	shellIDs  *shellidentity.Service
	expiry    *rq.LoginExpiry
	logins    *identitylogin.Service
	installer *toolinstall.Service
	github    ghauth.Service
	locks     *rq.HostProbeLocks
	agy       *rq.AgyDeps

	identityKinds *identitykind.Service
	shims         *shimrefresh.Service
}

func init() {
	allowedNil["hostSvc.agy"] = "misc（#2564 M10）：c.run.quotaStore 還沒建；建好後 wireHostAgy 會建 AgyDeps 並接上 agy 登出"
	allowedNil["hostSvc.agy.Probes"] = "W2 #2521：額度 poller 建 AgyProbes 後指派 c.hostSvc.agy.Probes；在那之前身份登入後不會立刻重探額度"
	allowedNil["hostSvc.agy.Sleep"] = "nil 時用 ctx 可取消的計時器"
	allowedNil["hostSvc.logins.d.Muse"] = "#2561：muse 的 shadow 目錄準備還沒有 Go 實作；沒有時只記警告、照常開登入"
	allowedNil["hostSvc.shells.deps.afterQuotaCheck"] = "套件內測試的插入點"
	allowedNil["hostSvc.assist.deps.afterTyped"] = "套件內測試的插入點"
}

func wireHostServices(c *core) error {
	in := &c.lcTurn.in
	in.Hosts, in.Identities, in.HostEvents, in.Recheck = c.hosts.auth, c.hosts.tools, hostEvents{c}, c.hosts.recheck
	if err := wireHostShells(c); err != nil {
		return err
	}
	if err := wireHostBulk(c); err != nil {
		return err
	}
	if err := wireHostLogins(c); err != nil {
		return err
	}
	if err := wireHostIdentityKinds(c); err != nil {
		return err
	}
	if err := wireHostShims(c); err != nil {
		return err
	}
	w := &c.hostSvc
	gh, err := ghauth.New(ghauth.Deps{Hosts: c.hosts.auth, Exec: c.rt.HostExec, HTTP: c.deny, Clock: c.rt.Clock, Tasks: c.rt.BgTasks})
	if err != nil {
		return err
	}
	w.github = gh
	hostgh.Configure(hostgh.Runtime{GitHub: gh})
	hostcrud.Bind(hostcrud.Env{
		Store: c.hosts.cfg, Hosts: c.hosts.conns.mgr,
		LiveProjects: hostcrud.DBLiveProjects(c.conn), BotsNeedingCleanup: hostcrud.DBBotsNeedingCleanup(c.conn, hostEvents{c}.IsSharedHost),
		Emit: c.hostEmit, EmitDaemonStatus: c.emitDaemonStatus,
	}.WithBaseline(w.baseline))

	rt := c.hosts.cclass
	rt.Shells = cclass.ShellService{Service: w.shells}
	rt.Stream = http.HandlerFunc(serveShellStream)
	rt.Login = w.assist
	rt.ShellIDs = w.shellIDs
	rt.Due = cclass.BulkDue{Bulk: w.bulk}
	cclass.Configure(*rt)
	c.api.state.Hosts = c.hostsList
	c.api.state.RestartBatch = w.bulk.RunningBatch
	c.onShutdown = append(c.onShutdown, w.bulk.Close, hostcrud.Unbind, hostlogin.Reset, hostgh.Reset)
	return nil
}

func (c *core) hostEmit(ctx context.Context, kind string, payload any) {
	if err := c.bus.Emit(ctx, kind, payload); err != nil {
		slog.Warn("host event not emitted", "kind", kind, "error", err)
	}
}

func serveShellStream(w http.ResponseWriter, r *http.Request) {
	h := liveWS.Load()
	if h == nil {
		deps.Proxy(w, r)
		return
	}
	h.ServeShellStream(w, r)
}

type shadowHerdrRoutes struct{ c *core }

var _ herdrport.Routes = shadowHerdrRoutes{}

func (r shadowHerdrRoutes) HostClient(host ports.HostID) (*herdr.Client, bool) {
	_, known := r.c.hosts.sessions.SessionForHost(host)
	return nil, known
}

func (r shadowHerdrRoutes) SessionClient(ports.HostID, ports.SessionID) (*herdr.Client, bool) {
	_ = r.c.deny.refuse("herdr client")
	return nil, false
}

func wireHostShells(c *core) error {
	w := &c.hostSvc
	routes := shadowHerdrRoutes{c}
	w.clients = &herdrport.Hosts{Fences: c.hosts.auth, Sessions: hostwire.HerdrSessions{Sessions: c.hosts.sessions}, Routes: routes}
	w.live = panelive.New(time.Now)
	w.side = &reconcile.Side{Store: c.store, Events: c.bus, Live: w.live}
	panes, err := reconcile.NewPanes(reconcile.PaneDeps{Store: c.store, Hosts: w.clients, Herdr: c.rt.HerdrPort, Probe: c.rt.PaneProbe, Side: w.side, Events: c.bus})
	if err != nil {
		return err
	}
	w.panes = panes
	effects := &hostshell.Effects{Drafts: w.side}
	w.shells, err = hostshell.New(hostshell.Deps{
		Store: c.store, Hosts: hostshell.HostAccess{Clients: w.clients, Homes: c.hosts.auth}, Herdr: c.rt.HerdrPort, Probe: c.rt.PaneProbe,
		Hints:   spawnhints.Store{DB: c.store, Clock: c.rt.Clock, Sessions: apiRelaySessions{c.hosts.sessions}},
		Tracked: panes, Side: effects, Live: w.live, Now: time.Now,
	})
	if err != nil {
		return err
	}
	source, err := hostshell.NewStreamSource(w.shells, routes)
	if err != nil {
		return err
	}
	w.hub = shellstream.NewHub(shellstream.Options{Source: source, Background: c.lifetime(), Warn: slog.Warn})
	w.assist, err = loginassist.New(loginassist.Deps{
		Shells: w.shells, Hosts: loginassist.HostAccess{Fences: c.hosts.auth, Sessions: w.clients}, Herdr: c.rt.HerdrPort, Outcome: loginOutcome{c},
	})
	if err != nil {
		return err
	}
	effects.BindLogin(w.assist.Forget)
	effects.BindStream(w.hub.Wake)
	w.shellIDs, err = shellidentity.New(shellidentity.Deps{
		Store: c.store, Hosts: c.hosts.auth, Exec: c.rt.HostExec,
		Identities:  shellidentity.CacheIdentities{Cache: c.hosts.tools, Auth: c.hosts.auth, Configured: c.hosts.conns.peers.identities},
		Fence:       shellidentity.ProcessFence{},
		HostChanged: c.hosts.changes.HostChanged,
	})
	if err != nil {
		return err
	}
	w.expiry = rq.NewLoginExpiry(rq.ExpiryDeps{
		Fences: c.hosts.auth, FS: c.rt.LocalFS, Exec: c.rt.HostExec, Clock: c.rt.Clock,
		Dirs: c.claudeLoginDirs, Detected: c.detectedLoginExpiries, Push: loginExpiryPush{c}, Emit: hostChangedEmitter{c},
	})
	return nil
}

func (c *core) forgetHostServices(ctx context.Context, host string) {
	w := &c.hostSvc
	if quotas := c.run.quotaStore; quotas != nil {
		readings, _ := quotas.Readings()
		for key := range readings {
			if strings.HasPrefix(key, host+"/") {
				quotas.Forget(key)
				c.hostEmit(ctx, "quota_updated", map[string]any{"kind": key, "host": host, "quota": nil})
			}
		}
	}
	c.run.modelsCache.ForgetHost(host)
	w.shells.ForgetHost(host)
	w.assist.ForgetHost(host)
}

type loginOutcome struct{ c *core }

func (o loginOutcome) LoginFinished(ctx context.Context, host, identity string) {
	o.c.lcTurn.logins.ClearAndPush(ctx, host, identity)
	o.c.hostSvc.expiry.RefreshHost(ctx, host)
}

type hostChangedEmitter struct{ c *core }

func (e hostChangedEmitter) EmitHostChanged(ctx context.Context, fence ports.HostFence) bool {
	return e.c.hosts.changes.Publish(ctx, fence)
}

type loginExpiryPush struct{ c *core }

func (p loginExpiryPush) Spawn(ctx context.Context, host, account, stage string, expiresAtMS int64) {
	if svc := p.c.webPush(); svc != nil {
		svc.SpawnLoginExpiryPush(ctx, host, account, stage, expiresAtMS)
	}
}

func (p loginExpiryPush) Clear(_ context.Context, host, account string) {
	if svc := p.c.webPush(); svc != nil {
		svc.AuthQuota().ClearLoginExpiry(host, account)
	}
}

func (c *core) claudeLoginDirs(ctx context.Context, host, home string) map[string]string {
	fallback := home + "/.claude"
	dirs := map[string]string{"cc0": fallback}
	list, err := c.lcRun.launcher.Identities(ctx, host)
	if err != nil {
		slog.Warn("identities unreadable; claude login expiry reads the default account only", "host", host, "error", err)
		return dirs
	}
	for _, idn := range list {
		if idn.Kind != "claude" {
			continue
		}
		dirs[idn.Name] = fallback
		if dir, ok := idn.Env["CLAUDE_CONFIG_DIR"]; ok {
			dirs[idn.Name] = config.ExpandHome(dir, home)
		}
	}
	return dirs
}

func (c *core) detectedLoginExpiries(host string) map[string]int64 {
	out := map[string]int64{}
	ht, _ := c.hosts.tools.Snapshot(host)
	for name, info := range ht.Identities {
		if info.Kind == "claude" && info.LoginExpiresAt != nil {
			out[name] = *info.LoginExpiresAt
		}
	}
	return out
}

type bulkLifecycle struct{ c *core }

var _ reconcile.Lifecycle = bulkLifecycle{}

func (l bulkLifecycle) RestartBot(ctx context.Context, botID string, opts ports.StartOpts, fence *ports.HostFence) (string, error) {
	return l.c.lcRun.start.RestartBot(ctx, botID, opts, fence)
}

func (l bulkLifecycle) StartBot(ctx context.Context, botID string, opts ports.StartOpts) (string, error) {
	return l.c.lcRun.start.StartBotWith(ctx, botID, opts)
}

func (l bulkLifecycle) RunAlive(ctx context.Context, run db.Run, _ db.Bot) bool {
	return l.c.lcRun.stop.RunAlive(ctx, run)
}

func (l bulkLifecycle) MarkRunExited(ctx context.Context, runID, reason string) {
	l.c.lcRun.run.MarkRunExited(ctx, runID, reason)
}

func (l bulkLifecycle) EmitBotStatus(ctx context.Context, botID string) {
	botStatusEmitter{l.c}.EmitBotStatus(ctx, botID)
}

type currentHosts struct{ c *core }

func (h currentHosts) IsCurrent(ctx context.Context, fence ports.HostFence) bool {
	ok, err := h.c.hosts.auth.IsCurrent(ctx, fence)
	return err == nil && ok
}

type supervisorOpLock struct{ c *core }

func (l supervisorOpLock) LockSupervisor(ctx context.Context) (func(), error) {
	return l.c.sup.w.Lock.Lock(ctx)
}

func wireHostBulk(c *core) error {
	bulk, err := reconcile.NewBulk(reconcile.BulkDeps{
		Store: c.store, Lifecycle: bulkLifecycle{c}, Jobs: lcrunwire.StartBackgroundJobs{B: c.lcRun.run.Base},
		Events: c.bus, Hosts: currentHosts{c}, SupervisorLock: supervisorOpLock{c},
	})
	c.hostSvc.bulk = bulk
	return err
}
