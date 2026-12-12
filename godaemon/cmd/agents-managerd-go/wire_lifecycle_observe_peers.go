package main

import (
	"context"
	"errors"
	"log/slog"
	"path/filepath"
	"sort"
	"sync"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/agentrelay"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/cacheclock"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/hostauth"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/hostexec"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/agybusy"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/childruntime"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/hookproc"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/observewire"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/quota"
	runquota "github.com/Eden-Sun/agents-manager/godaemon/internal/runners/quota"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/tools"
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
	"hosts":        "W6 #2525：hostauth.Manager 未指派，主機一律視為未連線",
	"sessions":     "W6 #2525：hostwire.Sessions 未指派，pane 一律找不到 session",
	"identities":   "W6 #2525：identities（ForHost／LocalHome）未指派，身份 home 一律未知",
	"remoteHomes":  "wireLifecycleObserve 指派 hostauth.Manager.CachedHome；未指派時遠端 home 一律未知",
	"hostHomes":    "W6 #2525：hostauth.Manager.Home 未指派",
	"tools":        "W6 #2525：tools.Cache 沒有匯出整張表（HostTools／utc_offset_secs），暫回空表",
	"queue":        "W1B #2519：queue.Service 未指派",
	"nudges":       "W1B #2519：resume nudger 未指派",
	"owed":         "W1B #2519：owed deliveries 未指派",
	"keepWarm":     "W1E #2530：wireLifecycleTurn 未經 bindTurn 交出 c.lcTurn.keepWarm",
	"cacheClock":   "W1E #2530：wireLifecycleTurn 未經 bindTurn 交出 cacheclock.Clock 單一實例 c.lcTurn.ledger",
	"loss":         "W1A #2518：start.Service（ContextLost）未指派",
	"interrupts":   "W1A #2518：stop.Service 未指派",
	"background":   "W1A #2518：背景工作計數未指派",
	"alerts":       "W1A #2518：child alerts 未指派",
	"messages":     "W1D #2529：messages.Service 未指派",
	"progress":     "W1D #2529：poller.Service（ArmProgress）未指派",
	"reconcile":    "W2 #2521：reconcile.Runner.ScheduleDeferredPass 未指派，暫不排延後 pass",
	"claims":       "W1D #2529：judge.CollisionSpawner 缺 CheckClaimCollision 介面，暫不查撞單",
	"limits":       "W1D #2529：judge 的 NoteCleared 未指派，清撞限後不通知 judge",
	"notices":      "W1B #2519：delivery.CodexNotices 缺 ScheduleCodexNoticeCapture 介面，暫不排擷取",
	"blocked":      "W1A #2518：pending_question 的 blocked reason 表未移植，暫視為沒有",
	"quotaIDs":     "W2 #2521：quota.Identities 未指派，身份一律未知",
	"quotas":       "W2 #2521：quota.Store 單一實例未指派，暫用 observe 自建的一顆（只寫 shadow DB）",
	"agyBusy":      "W1D #2539：agybusy.Tracker 單一實例未指派，暫用 observe 自建的一顆（送達端看不到）",
	"relays":       "W1B #2519：agentrelay.Store 單一實例未指派，暫用 observe 自建的一顆（送達端看不到）",
	"limitHits":    "L5（#2564）：turn_error 的 mark_claude_limit_hit／mark_agy_limit_hit 尚無 Go 實作，回 Unported",
	"apiErrors":    "L5（#2564）：api_error_nudge 的 after_stop_failure 尚無 Go 實作，不補續行提示",
	"rt.EventSink": "W8 #2526",
	"rt.TurnClose": "W1E #2530",
	"rt.PaneProbe": "W6 #2525",
}

var obsUnported = []string{"limitHits", "apiErrors"}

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
	gap := func(name string) { r.missing[name] = obsFallbackNotes[name] }
	h.fallbackMu.Lock()
	defer h.fallbackMu.Unlock()
	if r.hosts == nil {
		gap("hosts")
		r.hosts = obsNoHosts{}
	}
	if r.hostHomes == nil {
		gap("hostHomes")
		r.hostHomes = obsNoHosts{}
	}
	if r.sessions == nil {
		gap("sessions")
		r.sessions = obsNoSessions{}
	}
	if identities == nil {
		gap("identities")
	}
	if remoteHomes == nil {
		gap("remoteHomes")
	}
	if r.tools == nil {
		gap("tools")
		r.tools = obsNoTools{}
	}
	for name, open := range map[string]bool{
		"queue": r.queue == nil, "nudges": r.nudges == nil, "owed": r.owed == nil, "keepWarm": r.keepWarm == nil,
		"cacheClock": r.cacheClock == nil, "loss": r.loss == nil, "interrupts": r.interrupts == nil,
		"background": r.background == nil, "alerts": r.alerts == nil,
		"messages": r.messages == nil, "progress": r.progress == nil,
		"rt.EventSink": c.rt.EventSink == nil, "rt.TurnClose": c.rt.TurnClose == nil, "rt.PaneProbe": c.rt.PaneProbe == nil,
	} {
		if open {
			gap(name)
		}
	}
	if r.reconcile == nil {
		gap("reconcile")
		r.reconcile = obsNoop{}
	}
	if r.claims == nil {
		gap("claims")
		r.claims = obsNoop{}
	}
	if r.notices == nil {
		gap("notices")
		r.notices = obsNoop{}
	}
	if r.blocked == nil {
		gap("blocked")
		r.blocked = obsNoop{}
	}
	if r.quotaIDs == nil {
		gap("quotaIDs")
		r.quotaIDs = obsNoop{}
	}
	if r.quotas == nil {
		gap("quotas")
		if h.fallbackQuotas == nil {
			h.fallbackQuotas = quota.NewStore(filepath.Join(c.shadowRoot, "observe-quota"), r.quotaIDs, obsNoop{}, quota.SQLCache{DB: c.conn},
				func(kind string, payload map[string]any) {
					warnObs("quota event", c.bus.Emit(context.Background(), kind, payload))
				})
		}
		r.quotas = h.fallbackQuotas
	}
	if r.limits == nil {
		gap("limits")
		r.limits = obsLimits{d: runquota.ClearDeps{DB: c.store, Quotas: r.quotas, Push: obsNoop{}, Judge: obsNoop{}, Ids: r.quotaIDs}}
	}
	if r.agyBusy == nil {
		gap("agyBusy")
		if h.fallbackBusy == nil {
			h.fallbackBusy = agybusy.New(c.store, c.rt.Clock, nil)
		}
		r.agyBusy = h.fallbackBusy
	}
	if r.relays == nil {
		gap("relays")
		if h.fallbackRelays == nil {
			h.fallbackRelays = agentrelay.New(c.rt.Clock)
		}
		r.relays = h.fallbackRelays
	}
	for _, name := range obsUnported {
		gap(name)
	}
	return r
}

func warnObs(what string, err error) {
	if err != nil {
		slog.Warn("lifecycle observe: "+what, "error", err)
	}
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

var errObsNoHost = errors.New("主機權威未接上（W6 #2525）")

type obsNoHosts struct{}

func (obsNoHosts) Fence(context.Context, ports.HostID) (*ports.HostFence, error) {
	return nil, errObsNoHost
}
func (obsNoHosts) RunIfCurrent(context.Context, ports.HostFence, func(context.Context) error) (bool, error) {
	return false, nil
}
func (obsNoHosts) Resolve(ports.HostID) (hostexec.HostEntry, bool) {
	return hostexec.HostEntry{}, false
}
func (obsNoHosts) Home(context.Context, ports.HostFence) (string, error) { return "", errObsNoHost }

type obsNoSessions struct{}

func (obsNoSessions) SessionForHost(context.Context, ports.HostID) (ports.SessionID, bool) {
	return "", false
}

type obsNoTools struct{}

func (obsNoTools) HostTools(context.Context) map[string]tools.HostTools {
	return map[string]tools.HostTools{}
}

type obsNoop struct{}

func (obsNoop) ScheduleDeferredPass(string)                                  {}
func (obsNoop) CheckClaimCollision(context.Context, hookproc.ClaimAsk) error { return nil }
func (obsNoop) ScheduleCodexNoticeCapture(ports.BotID, ports.RunID)          {}
func (obsNoop) IsSet(ports.RunID) bool                                       { return false }
func (obsNoop) Forget(ports.RunID)                                           {}
func (obsNoop) IdentityForHost(string, string) (quota.IdentityCfg, bool) {
	return quota.IdentityCfg{}, false
}
func (obsNoop) HostToolsDetected(string) bool                                            { return false }
func (obsNoop) IsCurrent(*quota.Fence) bool                                              { return true }
func (obsNoop) SpawnQuotaPush(context.Context, string, string, *string, *string, string) {}
func (obsNoop) ClearQuota(string)                                                        {}
func (obsNoop) NoteCleared(context.Context, string) error                                { return nil }
