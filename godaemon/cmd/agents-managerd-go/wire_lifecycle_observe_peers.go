package main

import (
	"context"
	"errors"
	"log/slog"
	"sort"
	"sync"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/agentrelay"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/cacheclock"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/hostauth"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/agybusy"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/childruntime"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/hookproc"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/observewire"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/quota"
	runquota "github.com/Eden-Sun/agents-manager/godaemon/internal/runners/quota"
)

type obsPeers struct {
	mu          sync.RWMutex
	hosts       observewire.HostGate
	sessions    observewire.Sessions
	identities  observewire.Identities
	remoteHomes observewire.RemoteHomes
	hostHomes   observewire.HostHomes
	tools       observewire.HostToolsTable
	queue       observewire.QueueFlusher
	keepWarm    observewire.WarmCompacts
	loss        observewire.ContextLoss
	nudges      observewire.ResumeNudges
	reconcile   observewire.DeferredPasses
	claims      observewire.ClaimChecker
	owed        observewire.OwedSettler
	limits      observewire.LimitClearer
	notices     observewire.CodexNoticeScheduler
	background  observewire.BackgroundJobs
	blocked     observewire.BlockedReasons
	alerts      observewire.ChildAlerts
	messages    observewire.MessageEvents
	progress    observewire.ProgressArmer
	interrupts  hookproc.Interrupts
	quotaIDs    quota.Identities
	quotas      *quota.Store
	agyBusy     *agybusy.Tracker
	relays      *agentrelay.Store
	cacheClock  *cacheclock.Clock
}

type obsResolved struct {
	hosts      observewire.HostGate
	sessions   observewire.Sessions
	hostHomes  observewire.HostHomes
	tools      observewire.HostToolsTable
	queue      observewire.QueueFlusher
	keepWarm   observewire.WarmCompacts
	loss       observewire.ContextLoss
	nudges     observewire.ResumeNudges
	reconcile  observewire.DeferredPasses
	claims     observewire.ClaimChecker
	owed       observewire.OwedSettler
	limits     observewire.LimitClearer
	notices    observewire.CodexNoticeScheduler
	background observewire.BackgroundJobs
	blocked    observewire.BlockedReasons
	alerts     observewire.ChildAlerts
	messages   observewire.MessageEvents
	progress   observewire.ProgressArmer
	interrupts hookproc.Interrupts
	quotaIDs   quota.Identities
	quotas     *quota.Store
	agyBusy    *agybusy.Tracker
	relays     *agentrelay.Store
	cacheClock *cacheclock.Clock
	missing    map[string]string
}

var obsFallbackNotes = map[string]string{
	"keepWarm":     "W1E #2530：wireLifecycleTurn 未經 bindTurn 交出 c.lcTurn.keepWarm",
	"cacheClock":   "W1E #2530：wireLifecycleTurn 未經 bindTurn 交出 cacheclock.Clock 單一實例 c.lcTurn.ledger",
	"messages":     "life L1（#2564）：messages.Service 未指派",
	"progress":     "life L1（#2564）：poller.Service（ArmProgress）未指派",
	"claims":       "life L1（#2564）：judge.CollisionSpawner 未指派，暫不查撞單",
	"limits":       "life L1（#2564）：清撞限未指派，清撞限後不通知 judge；quotas 也沒接時回錯誤、撞限保留",
	"reconcile":    "life（#2564）：已接到 c.lcRun.peers.Reconcile，core 還沒有人建 reconcile.Runner，暫不排延後 pass",
	"notices":      "life L1（#2564）：已接到 c.lcRun.peers.ScheduleCodexNoticeCapture，500 ms 延後排程與 poller.NoticeHost 還沒有實作，暫不排擷取",
	"blocked":      "life L7（#2564）：blocked_reason 表未移植，暫視為沒有",
	"quotaIDs":     "misc M10（#2564）：runnersPeersOf 未給 quotaIDs，身份一律未知",
	"quotas":       "misc M10（#2564）：runnersPeersOf 未給齊，c.run.quotaStore 還沒建；statusline 讀到的額度丟棄、不另建替身",
	"rt.EventSink": "W8 #2526",
	"rt.TurnClose": "W1E #2530",
	"rt.PaneProbe": "W6 #2525",
}

const obsNotBound = "wireLifecycleObserveBind 還沒指派"

func obsOwner(name string) string {
	if note := obsFallbackNotes[name]; note != "" {
		return note
	}
	return obsNotBound
}

var obsUnported = []string{}

func (p *obsPeers) bindTurn(ledger *cacheclock.Clock, warm observewire.WarmCompacts) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.cacheClock, p.keepWarm = ledger, warm
}

func (w *lifecycleObserveWiring) Missing() []string {
	r := w.hooks.resolve()
	out := make([]string, 0, len(r.missing))
	for name := range r.missing {
		out = append(out, name)
	}
	sort.Strings(out)
	return out
}

func (h *obsHooks) resolve() obsResolved {
	c, p := h.c, h.c.lcObs.peers
	p.mu.RLock()
	r := obsResolved{
		hosts: p.hosts, sessions: p.sessions, hostHomes: p.hostHomes, tools: p.tools, queue: p.queue,
		keepWarm: p.keepWarm, loss: p.loss, nudges: p.nudges, reconcile: p.reconcile, claims: p.claims,
		owed: p.owed, limits: p.limits, notices: p.notices, background: p.background, blocked: p.blocked,
		alerts: p.alerts, messages: p.messages, progress: p.progress,
		interrupts: p.interrupts, quotaIDs: p.quotaIDs, quotas: p.quotas,
		agyBusy: p.agyBusy, relays: p.relays, cacheClock: p.cacheClock, missing: map[string]string{},
	}
	identities, remoteHomes := p.identities, p.remoteHomes
	p.mu.RUnlock()
	gap := func(name string) { r.missing[name] = obsOwner(name) }
	for name, open := range map[string]bool{
		"hosts": r.hosts == nil, "hostHomes": r.hostHomes == nil, "sessions": r.sessions == nil, "tools": r.tools == nil,
		"identities": identities == nil, "remoteHomes": remoteHomes == nil,
		"queue": r.queue == nil, "nudges": r.nudges == nil, "owed": r.owed == nil, "keepWarm": r.keepWarm == nil,
		"cacheClock": r.cacheClock == nil, "loss": r.loss == nil, "interrupts": r.interrupts == nil,
		"background": r.background == nil, "alerts": r.alerts == nil, "agyBusy": r.agyBusy == nil, "relays": r.relays == nil,
		"messages": r.messages == nil, "progress": r.progress == nil,
		"reconcile": obsOpen(r.reconcile), "notices": obsOpen(r.notices), "claims": r.claims == nil, "blocked": r.blocked == nil,
		"quotaIDs": r.quotaIDs == nil, "quotas": r.quotas == nil, "limits": r.limits == nil,
		"rt.EventSink": c.rt.EventSink == nil, "rt.TurnClose": c.rt.TurnClose == nil, "rt.PaneProbe": c.rt.PaneProbe == nil,
	} {
		if open {
			gap(name)
		}
	}
	if r.reconcile == nil {
		r.reconcile = obsNoop{}
	}
	if r.claims == nil {
		r.claims = obsNoop{}
	}
	if r.notices == nil {
		r.notices = obsNoop{}
	}
	if r.blocked == nil {
		r.blocked = obsNoop{}
	}
	if r.quotaIDs == nil {
		r.quotaIDs = obsNoop{}
	}
	if r.limits == nil {
		if r.quotas == nil {
			r.limits = obsNoLimits{}
		} else {
			r.limits = obsLimits{d: runquota.ClearDeps{DB: c.store, Quotas: r.quotas, Push: obsNoop{}, Judge: obsNoop{}, Ids: r.quotaIDs}}
		}
	}
	for _, name := range obsUnported {
		gap(name)
	}
	return r
}

func (r obsResolved) quotaWriter() observewire.QuotaWriter {
	if r.quotas == nil {
		return obsNoQuotas{}
	}
	return r.quotas
}

type obsIdentities struct{ peers *obsPeers }

func (a obsIdentities) get() observewire.Identities {
	a.peers.mu.RLock()
	defer a.peers.mu.RUnlock()
	return a.peers.identities
}

func (a obsIdentities) ForHost(ctx context.Context, host, name string) *ports.IdentityInfo {
	if ids := a.get(); ids != nil {
		return ids.ForHost(ctx, host, name)
	}
	obsPeerMissing("identities")
	return nil
}

func (a obsIdentities) LocalHome() string {
	if ids := a.get(); ids != nil {
		return ids.LocalHome()
	}
	obsPeerMissing("identities")
	return ""
}

type obsRemoteHomes struct{ peers *obsPeers }

func (a obsRemoteHomes) CachedHome(ctx context.Context, host string) (string, bool) {
	a.peers.mu.RLock()
	r := a.peers.remoteHomes
	a.peers.mu.RUnlock()
	if r != nil {
		return r.CachedHome(ctx, host)
	}
	obsPeerMissing("remoteHomes")
	return "", false
}

type obsCachedHomes struct{ auth *hostauth.Manager }

func (a obsCachedHomes) CachedHome(_ context.Context, host string) (string, bool) {
	return a.auth.CachedHome(host)
}

type obsAgyWindow struct{ cfg *config.Store }

func (a obsAgyWindow) AgyContextWindow(context.Context) uint64 {
	cfg, err := a.cfg.Get()
	if err != nil {
		slog.Warn("config unreadable; using the default agy context window", "error", err)
		return config.AgyContextWindowDefault
	}
	return cfg.Agy.ContextWindowTokens
}

type obsChild struct{ io liveIO }

func (o obsChild) Follow(ctx context.Context, bot ports.BotID, model, effort *string) error {
	return childruntime.Follow(ctx, o.io.c.store, o.io.emit, bot, model, effort)
}

type obsLimits struct{ d runquota.ClearDeps }

func (l obsLimits) ClearLimitHitForBotIfOlderThan(ctx context.Context, bot db.Bot, at time.Time) (bool, error) {
	return runquota.ClearLimitHitForBotIfOlderThan(ctx, l.d, bot, at)
}

type obsNoLimits struct{}

func (obsNoLimits) ClearLimitHitForBotIfOlderThan(context.Context, db.Bot, time.Time) (bool, error) {
	obsPeerMissing("limits")
	return false, errObsNoQuota
}

var errObsNoQuota = errors.New("quota.Store 未接上（misc M10，#2564）")

type obsNoQuotas struct{}

func (obsNoQuotas) Set(string, string, quota.Quota) { obsPeerMissing("quotas") }

type obsNoop struct{}

func (obsNoop) ScheduleDeferredPass(string)                                  {}
func (obsNoop) CheckClaimCollision(context.Context, hookproc.ClaimAsk) error { return nil }
func (obsNoop) ScheduleCodexNoticeCapture(ports.BotID, ports.RunID)          {}
func (obsNoop) IsSet(ports.RunID) bool                                       { return false }
func (obsNoop) Forget(ports.RunID)                                           {}
func (obsNoop) IdentityForHost(string, string) (quota.IdentityCfg, bool) {
	return quota.IdentityCfg{}, false
}
func (obsNoop) HostToolsDetected(string) bool             { return false }
func (obsNoop) ClearQuota(string)                         {}
func (obsNoop) NoteCleared(context.Context, string) error { return nil }
