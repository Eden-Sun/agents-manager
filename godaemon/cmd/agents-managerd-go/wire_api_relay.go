package main

import (
	"context"
	"fmt"
	"log/slog"
	"strings"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/agentrelay"
	apicore "github.com/Eden-Sun/agents-manager/godaemon/internal/api/core"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/hostwire"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ledger"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/live"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/poller"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/prompt"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/start"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/transcript"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/quota"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/relay/expertcluster"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/relaypolicy"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/runners/reconcile"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/runners/relay"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/runners/runaux"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/runners/runwire"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/spawnhints"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/tools"
)

const (
	relayRoutePane     = "/relay/pane"
	relayRouteClaim    = "/relay/spawn/claim"
	relayRouteAnnounce = "/relay/announce"
	relaySpawnPrefix   = "/relay/spawn/"
)

type apiRelayWiring struct {
	deps        *relay.Deps
	watch       *live.Relay
	cluster     *apiRelayCluster
	notePurpose func(ctx context.Context, host, pane string, bot db.Bot, purpose string) error
}

func wireAPIRelay(c *core) {
	sessions := apiRelaySessions{c.hosts.sessions}
	watch := live.NewRelay(c.store, apiRelayHooks{c: c, sessions: sessions}, c.rt.BgTasks)
	cluster := &apiRelayCluster{c: c}
	late := apiRelayQuota{c}
	hosts := apiRelayHosts{runwire.SpawnHosts{Auth: c.hosts.authority, Sessions: c.rt.HostRuntime, Herdr: c.rt.HerdrPort}}
	d := &relay.Deps{
		Store: c.store, Locks: c.run.relayLocks, Gate: c.run.spawnGate, Clock: c.rt.Clock, Mode: c.rt.Mode,
		Prompter: apiRelayPrompter{c.lcSend.send.Orchestrator}, Turns: c.lcSend.send.Orchestrator, Announce: c.lcSend.send.Queue,
		Inbox: c.lcRun.run.Inbox, Clusters: cluster, Ledger: ledger.DeputyLedger{Store: c.store}, APIBots: apiRelayAPIBots{},
		Activity: apiRelayActivity{c}, Background: apiRelayBackground{c},
		Hosts: hosts, Herdr: hosts, Roles: relay.StoreRoles{Store: c.store},
		Support: apiRelaySupport{
			c:     c,
			tools: runwire.Tools{View: c.hosts.tools, Config: c.apiRelayIdentities, Homes: c.hosts.authority},
			hints: spawnhints.Store{DB: c.store, Clock: c.rt.Clock, Sessions: sessions},
		},
		Watch: apiRelayWatch{Relay: watch, c: c}, Sessions: sessions, Relays: c.relayStore(), Emit: c.apiEmit,
	}
	d.Policy = relaypolicy.Policy{Store: c.store, Deputy: d}
	cluster.deps = &expertcluster.Deps{
		Store: c.store, Quotas: late, Identities: late, FiveHour: late,
		Menu: apiRelayMenu{c}, Deputy: d, Starter: apiRelayStarter{c.lcRun.start}, Clock: c.rt.Clock,
	}
	c.api.relay = apiRelayWiring{deps: d, watch: watch, cluster: cluster}
	deps.SetChildAuthenticator(apiChildAuth{d})
}

func (c *core) relayStore() *agentrelay.Store {
	p := c.lcObs.peers
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.relays == nil {
		p.relays = agentrelay.New(c.rt.Clock)
	}
	return p.relays
}

func (c *core) apiRelayIdentities() []tools.Identity {
	list, err := c.hosts.identities.Config()
	if err != nil {
		slog.Warn("relay: configured identities are unreadable", "error", err)
		return nil
	}
	return list
}

func (c *core) reconcileRunner() *reconcile.Runner {
	if get := c.lcRun.peers.Reconcile; get != nil {
		return get()
	}
	return nil
}

func (c *core) relayPreflight() start.Preflight {
	if get := c.lcRun.peers.StartPreflight; get != nil {
		if p := get(); wiredInput(p) {
			return p
		}
	}
	return nil
}

func (c *core) hasLoop(name string) bool {
	for _, l := range c.loops {
		if l.name == name {
			return true
		}
	}
	return false
}

func relayBot(ctx context.Context, store *db.CoreStore, id string) (*db.Bot, error) {
	var bot *db.Bot
	err := store.Read(func(q db.CoreConn) (err error) {
		bot, err = db.Fetch[db.Bot](ctx, q, id)
		return err
	})
	if err == nil && bot == nil {
		err = fmt.Errorf("bot `%s` not found", id)
	}
	return bot, err
}

func relayRun(ctx context.Context, store *db.CoreStore, id string) (*db.Run, error) {
	var run *db.Run
	err := store.Read(func(q db.CoreConn) (err error) {
		run, err = db.Fetch[db.Run](ctx, q, id)
		return err
	})
	if err == nil && run == nil {
		err = fmt.Errorf("run `%s` not found", id)
	}
	return run, err
}

type apiRelaySessions struct{ s *hostwire.Sessions }

var (
	_ relay.HostSessions   = apiRelaySessions{}
	_ apicore.HostSessions = apiRelaySessions{}
	_ spawnhints.Sessions  = apiRelaySessions{}
)

func (apiRelaySessions) PortMode() ports.Mode { return ports.ModeReplay }

func (s apiRelaySessions) SessionForHost(_ context.Context, host string) (string, bool) {
	return s.s.SessionForHost(host)
}

type apiRelayHosts struct{ runwire.SpawnHosts }

func (apiRelayHosts) PortMode() ports.Mode { return ports.ModeReplay }

type apiRelayReconcile struct{ c *core }

var _ apicore.HostReconciler = apiRelayReconcile{}

func (r apiRelayReconcile) RouteGap(string) string {
	if r.c.reconcileRunner() == nil {
		return "reconcile.Runner"
	}
	return ""
}

func (r apiRelayReconcile) ReconcileHostThrottled(ctx context.Context, host string) (bool, error) {
	if run := r.c.reconcileRunner(); run != nil {
		return run.ReconcileHostThrottled(ctx, host)
	}
	return false, apiPortMissing("reconcile.Runner")
}

type apiRelayPrompter struct{ o *prompt.Orchestrator }

var _ relay.Prompter = apiRelayPrompter{}

func (p apiRelayPrompter) PromptQueueIfBusy(ctx context.Context, bot, text, crid string, attachments []string, src relay.RelaySrc) (ports.PromptOut, error) {
	from := prompt.TrustedRelay(src.From)
	if src.DaemonNotice {
		from = prompt.DaemonNoticeRelay(src.From)
	}
	from.Auth = src.Auth
	return p.o.PromptFromAPIQueueIfBusy(ctx, bot, text, crid, attachments, from, false, nil)
}

type apiRelayAPIBots struct{}

var _ relay.APIBots = apiRelayAPIBots{}

func (apiRelayAPIBots) TotalCapReached(context.Context, string) (bool, string, string, error) {
	return false, "", "", apiPortMissing("relay.APIBots")
}

func (apiRelayAPIBots) NativeStart(context.Context, string) (*string, error) {
	return nil, apiPortMissing("relay.APIBots")
}

func (apiRelayAPIBots) NativePrompt(context.Context, string, string, string) (string, error) {
	return "", apiPortMissing("relay.APIBots")
}

type apiRelayActivity struct{ c *core }

var _ relay.ActivityProbe = apiRelayActivity{}

func (a apiRelayActivity) PaneStillBusy(ctx context.Context, runID string) bool {
	run, err := relayRun(ctx, a.c.store, runID)
	if err != nil || run.PaneID == nil {
		return false
	}
	text, err := rtSlots{a.c}.ReadRunPane(ctx, run.BotID, run.HerdrSession, *run.PaneID, ports.PaneReadVisible, 60)
	return err == nil && text != nil && poller.PaneStillBusy(a.c.rt.CaptureParser, *text)
}

type apiRelayBackground struct{ c *core }

var _ relay.BackgroundJobs = apiRelayBackground{}

func (b apiRelayBackground) Known(runID string) (int, bool) {
	n, ok := b.c.bgCounts.Known(runID)
	return int(n), ok
}

func (b apiRelayBackground) Refresh(ctx context.Context, runID, kind string) {
	refresh := b.c.lcRun.peers.RefreshBackgroundJobs
	if refresh == nil {
		slog.Warn("relay: background jobs refresh is not wired", "run", runID)
		return
	}
	if run, err := relayRun(ctx, b.c.store, runID); err == nil {
		refresh(ctx, *run, kind)
	}
}

type apiRelaySupport struct {
	c     *core
	tools runwire.Tools
	hints spawnhints.Store
}

var _ relay.SpawnSupport = apiRelaySupport{}

func (apiRelaySupport) PortMode() ports.Mode { return ports.ModeReplay }

func (s apiRelaySupport) RouteGap(route string) string {
	c := s.c
	permits := strings.HasPrefix(route, relaySpawnPrefix) && route != relayRouteClaim
	switch {
	case (route == relayRoutePane || route == relayRouteClaim) && c.reconcileRunner() == nil:
		return "reconcile.Runner"
	case (route == relayRoutePane || permits) && c.api.relay.notePurpose == nil:
		return "reconcile.PaneScan.NotePurpose"
	case permits && c.relayPreflight() == nil:
		return "start.Preflight.Pretrust"
	case permits && !c.hasLoop("models-refresh"):
		return "models-refresh"
	}
	return ""
}

func (s apiRelaySupport) IdentitiesForHost(ctx context.Context, host string) []relay.Identity {
	return s.tools.RelayIdentities(ctx, host)
}

func (s apiRelaySupport) CachedModels(_ context.Context, host, kind string, identity *string) (any, bool) {
	v, ok := s.c.run.modelsCache.Get(runaux.CacheKey(host, kind, identity))
	if !ok {
		return nil, false
	}
	return v, true
}

func (s apiRelaySupport) PretrustForStart(ctx context.Context, parentID, kind string, identity *string, host, cwd string) []string {
	p := s.c.relayPreflight()
	if p == nil {
		return []string{"pretrust is not wired"}
	}
	bot, err := relayBot(ctx, s.c.store, parentID)
	if err != nil {
		return []string{err.Error()}
	}
	child := *bot
	child.Kind, child.Identity, child.Cwd = kind, identity, &cwd
	return p.Pretrust(ctx, child, host, cwd)
}

func (s apiRelaySupport) NotePurpose(ctx context.Context, host, pane, botID, purpose string) error {
	note := s.c.api.relay.notePurpose
	if note == nil {
		return apiPortMissing("reconcile.PaneScan.NotePurpose")
	}
	bot, err := relayBot(ctx, s.c.store, botID)
	if err != nil {
		return err
	}
	return note(ctx, host, pane, *bot, purpose)
}

func (s apiRelaySupport) ClaimForRun(ctx context.Context, botID, parentRun, pane string) error {
	return s.hints.ClaimForRun(ctx, botID, parentRun, pane)
}

func (s apiRelaySupport) ScheduleDeferredPass(host string) {
	if r := s.c.reconcileRunner(); r != nil {
		r.ScheduleDeferredPass(host)
		return
	}
	slog.Warn("relay: reconcile is not wired; deferred pass skipped", "host", host)
}

func (s apiRelaySupport) RequestImmediatePass(host string) {
	if r := s.c.reconcileRunner(); r != nil {
		r.RequestImmediatePass(host)
		return
	}
	slog.Warn("relay: reconcile is not wired; immediate pass skipped", "host", host)
}

type apiRelayWatch struct {
	*live.Relay
	c *core
}

var _ relay.AnnounceWatch = apiRelayWatch{}

func (apiRelayWatch) PortMode() ports.Mode { return ports.ModeReplay }

func (w apiRelayWatch) RouteGap(route string) string {
	switch {
	case route != relayRouteAnnounce:
		return ""
	case w.c.lcSend.peers.ArmProgress == nil:
		return "poller.ArmProgress"
	case w.c.lcRun.peers.SweepDeadPanes == nil:
		return "SweepDeadPanes"
	}
	return ""
}

func (w apiRelayWatch) OnResolvedAnnounce(_ context.Context, fromBot, fromTurn, text string, run *db.Run) {
	w.Relay.OnResolvedAnnounce(w.c.lifetime(), fromBot, fromTurn, text, run)
}

type apiRelayHooks struct {
	c        *core
	sessions apiRelaySessions
}

var _ live.RelayHooks = apiRelayHooks{}

func (h apiRelayHooks) LockBot(ctx context.Context, bot string) func() {
	g, err := h.c.rt.BotLock.LockBot(context.WithoutCancel(ctx), bot)
	if err != nil {
		panic(fmt.Errorf("relay watch: bot lock without a cancellable context failed: %w", err))
	}
	return g.Unlock
}

func (h apiRelayHooks) EmitMessageAdded(ctx context.Context, bot string, m db.Message) {
	if svc := h.c.lcSend.peers.Messages; wiredInput(svc) {
		svc.EmitMessageAdded(ctx, bot, m)
		return
	}
	h.c.apiEmit("message_added", map[string]any{"bot_id": bot, "message": m})
}

func (h apiRelayHooks) TurnChanged(ctx context.Context, turn string) {
	if err := (rtSlots{h.c}).TurnChanged(ctx, turn); err != nil {
		slog.Warn("relay watch could not publish the turn change", "turn", turn, "error", err)
	}
}

func (h apiRelayHooks) ArmProgress(ctx context.Context, run, bot, turn string) {
	if arm := h.c.lcSend.peers.ArmProgress; arm != nil {
		arm(ctx, run, bot, turn)
		return
	}
	slog.Warn("relay watch: progress watchdog is not wired; not armed", "run", run, "turn", turn)
}

func (h apiRelayHooks) MarkRunExited(ctx context.Context, run, reason string) {
	h.c.lcRun.run.MarkRunExited(ctx, run, reason)
}

func (h apiRelayHooks) SweepDeadPanes(ctx context.Context) {
	if sweep := h.c.lcRun.peers.SweepDeadPanes; sweep != nil {
		sweep(ctx)
		return
	}
	slog.Warn("relay watch: dead pane sweep is not wired")
}

func (h apiRelayHooks) PaneGone(ctx context.Context, run db.Run) bool {
	return h.c.lcRun.stop.PaneGone(ctx, run)
}

func (h apiRelayHooks) ScreensFor(ctx context.Context, run db.Run) (live.Screens, string, bool) {
	return h.c.lcSend.send.RelayScreens(ctx, run)
}

func (h apiRelayHooks) DismissCompletion(ctx context.Context, screens live.Screens, pane, kind, screen, text string) (bool, error) {
	return h.c.lcSend.send.DismissRelayCompletion(ctx, screens, pane, kind, screen, text)
}

func (h apiRelayHooks) SessionForHost(ctx context.Context, host string) (string, bool) {
	return h.sessions.SessionForHost(ctx, host)
}

func (apiRelayHooks) IsSlashCommand(text string) bool { return transcript.IsSlashCommand(text) }

type apiRelayQuota struct{ c *core }

var (
	_ expertcluster.QuotaReader   = apiRelayQuota{}
	_ expertcluster.FiveHourRules = apiRelayQuota{}
	_ quota.Identities            = apiRelayQuota{}
)

func (q apiRelayQuota) Get(key string) (quota.Quota, bool) {
	if s := q.c.run.quotaStore; s != nil {
		return s.Get(key)
	}
	return quota.Quota{}, false
}

func (q apiRelayQuota) NoFiveHour(key string) bool {
	s := q.c.run.quotaStore
	return s != nil && s.NoFiveHour(key)
}

func (q apiRelayQuota) IdentityForHost(host, name string) (quota.IdentityCfg, bool) {
	if ids := q.c.run.peers.quotaIDs; ids != nil {
		return ids.IdentityForHost(host, name)
	}
	return quota.IdentityCfg{}, false
}

func (q apiRelayQuota) HostToolsDetected(host string) bool {
	ids := q.c.run.peers.quotaIDs
	return ids != nil && ids.HostToolsDetected(host)
}

type apiRelayMenu struct{ c *core }

var _ expertcluster.MenuOrder = apiRelayMenu{}

func (m apiRelayMenu) MenuPositions(projectID string) map[string]int {
	cfg, err := m.c.hosts.cfg.Get()
	if err != nil {
		slog.Warn("relay: the menu order is unreadable", "project", projectID, "error", err)
		return nil
	}
	for _, p := range cfg.Projects {
		if p.ID == nil || *p.ID != projectID {
			continue
		}
		out := make(map[string]int, len(p.Bots))
		for i, b := range p.Bots {
			if b.ID != nil {
				out[*b.ID] = i
			}
		}
		return out
	}
	return nil
}

type apiRelayStarter struct{ s *start.Service }

func (s apiRelayStarter) StartBot(ctx context.Context, bot string) error {
	_, err := s.s.StartBot(ctx, bot)
	return err
}

type apiRelayCluster struct {
	c    *core
	deps *expertcluster.Deps
}

var (
	_ apicore.ClusterSource = (*apiRelayCluster)(nil)
	_ relay.ClusterClaimer  = (*apiRelayCluster)(nil)
)

func (a *apiRelayCluster) RouteGap(string) string {
	if a.c.run.quotaStore == nil || a.c.run.peers.quotaIDs == nil {
		return "quota.Store"
	}
	return ""
}

func (a *apiRelayCluster) ready() error {
	if what := a.RouteGap(""); what != "" {
		return apiPortMissing(what)
	}
	return nil
}

func (a *apiRelayCluster) SenderScope(ctx context.Context, sender db.Bot) (*expertcluster.Scope, error) {
	if err := a.ready(); err != nil {
		return nil, err
	}
	return a.deps.SenderScope(ctx, sender)
}

func (a *apiRelayCluster) ProjectClusters(ctx context.Context, projectID string) ([]expertcluster.Cluster, error) {
	if err := a.ready(); err != nil {
		return nil, err
	}
	return a.deps.ProjectClusters(ctx, projectID)
}

func (a *apiRelayCluster) ProjectExecutors(ctx context.Context, projectID string) ([]expertcluster.Member, error) {
	if err := a.ready(); err != nil {
		return nil, err
	}
	return a.deps.ProjectExecutors(ctx, projectID)
}

func (a *apiRelayCluster) ClaimTarget(ctx context.Context, requestID, to, cluster string) (*string, error) {
	if err := a.ready(); err != nil {
		return nil, err
	}
	return a.deps.ClaimTarget(ctx, requestID, to, cluster)
}
