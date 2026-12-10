package main

import (
	"context"
	"errors"
	"log/slog"
	"sort"
	"strings"
	"sync"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/agentrelay"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/agy/statusline"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/cacheclock"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/compacting"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/agybusy"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/hookproc"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/hookrecv"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/observed"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/observewire"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/poller"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/stop"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/transcript"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/quota"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/sessionpaused"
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
	interrupts  hookproc.Interrupts
	quotaIDs    quota.Identities
	quotas      *quota.Store
	agyBusy     *agybusy.Tracker
	relays      *agentrelay.Store
	cacheClock  *cacheclock.Clock
}

var obsPeerOwners = map[string]string{
	"hosts":        "W6 #2525（hostauth.Manager：Fence／RunIfCurrent／Resolve）",
	"sessions":     "W6 #2525（各主機 herdr session）",
	"identities":   "W6 #2525（identities：ForHost／LocalHome）",
	"hostHomes":    "W6 #2525（hostauth.Manager.Home）",
	"tools":        "W6 #2525（tools 快取整張表）",
	"queue":        "W1B #2519（queue.Service.ScheduleFlushQueued）",
	"keepWarm":     "W1E #2530（keepwarm.Service.LastWarmCompactAt）",
	"loss":         "W1A #2518（start.Service：ContextLost／RetireContextLost）",
	"nudges":       "W1B #2519（prompt.Nudger.Poke）",
	"reconcile":    "W2 #2521（reconcile.Runner.ScheduleDeferredPass）",
	"claims":       "W1D #2529（judge collision CheckClaim）",
	"owed":         "W1B #2519（owed deliveries）",
	"limits":       "W2 #2521（runners/quota.ClearLimitHitForBotIfOlderThan）",
	"notices":      "W1B #2519（delivery.CodexNotices 的排程）",
	"background":   "W1A #2518（lcaux.BackgroundCounts）",
	"blocked":      "W1A #2518（pending_question 的 blocked reason 表）",
	"alerts":       "W1A #2518（lcaux.AlertState）",
	"interrupts":   "W1A #2518（stop.Service 的 hookproc.Interrupts）",
	"quotaIDs":     "W2 #2521（quota.Identities）",
	"quotas":       "W2 #2521（quota.Store 單一實例）",
	"agyBusy":      "W1D #2539（agybusy.Tracker 單一實例）",
	"relays":       "W1B #2519（agentrelay.Store 單一實例）",
	"cacheClock":   "W1E #2530（cacheclock.Clock 單一實例）",
	"rt.EventSink": "W8 #2526",
	"rt.TurnClose": "W1E #2530",
	"rt.PaneProbe": "W6 #2525",
	"lcPoll":       "W1D #2529（messages.Service、poller.Service）",
}

type obsRuntime struct {
	tracker    *observed.Tracker
	processor  *hookproc.Processor
	transcript transcript.Env
}

type lifecycleObserveWiring struct {
	unported       *observewire.Unported
	compacting     *compacting.Tracker
	paused         *sessionpaused.Tracker
	agyCompactions *statusline.Compactions
	screen         observed.Screen
	roots          *observewire.RootDeps
	peers          *obsPeers
	hooks          *obsHooks
}

func wireLifecycleObserve(c *core) error {
	c.rt.CaptureParser = observewire.NewCaptureParser(c.rt.Mode)
	peers := &obsPeers{}
	unported := observewire.NewUnported()
	roots := &observewire.RootDeps{
		Store: c.store, Files: c.rt.LocalFS,
		Identities: obsIdentities{peers}, Remote: obsRemoteHomes{peers: peers, fallback: unported},
	}
	c.rt.Transcripts = observewire.NewTranscriptAccess(c.rt.Mode, *roots)
	hooks := &obsHooks{c: c}
	c.lcObs = lifecycleObserveWiring{
		unported:       unported,
		compacting:     compacting.New(),
		paused:         sessionpaused.New(),
		agyCompactions: statusline.NewCompactions(),
		screen:         observewire.NewObservedScreen(c.rt.CaptureParser),
		roots:          roots,
		peers:          peers,
		hooks:          hooks,
	}
	c.events.in.HookProcessor = hooks
	c.events.in.StatusProcessor = hooks
	c.events.in.Receipt = hooks
	c.events.in.DangerousRm = unported
	c.events.in.DangerousBlock = unported
	c.events.in.FalseBlocked = unported
	c.events.in.ExternalTurns = unported
	c.events.in.Transcript = unported
	c.loops = append(c.loops, loop{name: "hook-spool-scanner", run: obsSpoolScanner(c)})
	return nil
}

func obsSpoolScanner(c *core) func(context.Context) {
	scan := pollSpoolScanner(c)
	return func(ctx context.Context) {
		if p := c.lcPoll.peers; p != nil {
			p.mu.Lock()
			if p.processor == nil {
				p.processor = c.lcObs.hooks
			}
			p.mu.Unlock()
		}
		scan(ctx)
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

type obsRemoteHomes struct {
	peers    *obsPeers
	fallback observewire.RemoteHomes
}

func (a obsRemoteHomes) CachedHome(ctx context.Context, host string) (string, bool) {
	a.peers.mu.RLock()
	r := a.peers.remoteHomes
	a.peers.mu.RUnlock()
	if r != nil {
		return r.CachedHome(ctx, host)
	}
	return a.fallback.CachedHome(ctx, host)
}

type obsEchoes struct{ store *db.CoreStore }

func (e obsEchoes) TurnEchoTexts(ctx context.Context, turn ports.TurnID) ([]string, error) {
	return poller.TurnEchoTexts(ctx, e.store, turn)
}

var obsPeerWarned sync.Map

func obsPeerMissing(name string) {
	if _, loaded := obsPeerWarned.LoadOrStore(name, true); !loaded {
		slog.Warn("接線缺口：lifecycle observe 需要的服務還沒接進來，走保守預設", "peer", name, "owner", obsPeerOwners[name])
	}
}

var errObsNotWired = errors.New("lifecycle observe 尚未接齊")

type obsHooks struct {
	c  *core
	mu sync.Mutex
	rt *obsRuntime
}

func (h *obsHooks) missing() []string {
	c, p := h.c, h.c.lcObs.peers
	p.mu.RLock()
	defer p.mu.RUnlock()
	holes := map[string]bool{
		"hosts": p.hosts == nil, "sessions": p.sessions == nil, "identities": p.identities == nil,
		"hostHomes": p.hostHomes == nil, "tools": p.tools == nil, "queue": p.queue == nil,
		"keepWarm": p.keepWarm == nil, "loss": p.loss == nil, "nudges": p.nudges == nil,
		"reconcile": p.reconcile == nil, "claims": p.claims == nil, "owed": p.owed == nil,
		"limits": p.limits == nil, "notices": p.notices == nil, "background": p.background == nil,
		"blocked": p.blocked == nil, "alerts": p.alerts == nil, "interrupts": p.interrupts == nil,
		"quotaIDs": p.quotaIDs == nil, "quotas": p.quotas == nil, "agyBusy": p.agyBusy == nil,
		"relays": p.relays == nil, "cacheClock": p.cacheClock == nil,
		"rt.EventSink": c.rt.EventSink == nil, "rt.TurnClose": c.rt.TurnClose == nil,
		"rt.PaneProbe": c.rt.PaneProbe == nil,
		"lcPoll":       c.lcPoll.messages == nil || c.lcPoll.progress == nil,
	}
	var out []string
	for name, open := range holes {
		if open {
			out = append(out, name)
		}
	}
	sort.Strings(out)
	return out
}

func (h *obsHooks) runtime() (*obsRuntime, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.rt != nil {
		return h.rt, nil
	}
	if open := h.missing(); len(open) != 0 {
		obsPeerMissing("runtime:" + strings.Join(open, ","))
		return nil, errors.Join(errObsNotWired, errors.New("缺 "+strings.Join(open, "、")))
	}
	h.rt = h.build()
	return h.rt, nil
}

func (h *obsHooks) build() *obsRuntime {
	c, w := h.c, h.c.lcObs
	p := w.peers
	p.mu.RLock()
	defer p.mu.RUnlock()
	clients := observewire.RunClients{Store: c.store, Hosts: p.hosts, Sessions: p.sessions, Herdr: c.rt.HerdrPort}
	tracker := observed.New(observed.Deps{
		Store: c.store, Clock: c.rt.Clock, Locks: c.rt.BotLock,
		Host: observewire.NewObservedHost(observewire.ObservedDeps{
			Clients: clients, Sink: c.rt.EventSink, Queue: p.queue,
			Background: p.background, Blocked: p.blocked, Alerts: p.alerts,
		}),
		Screen: w.screen, Compacting: w.compacting, Interrupt: stop.InterruptNote,
	})
	processor := hookproc.New(hookproc.Deps{
		DB: c.store, Clock: c.rt.Clock, Files: c.rt.LocalFS, Locks: c.rt.BotLock, Sink: c.rt.EventSink,
		Host: observewire.NewHookHost(observewire.HookDeps{
			Roots: *w.roots, Hosts: p.hosts, Sink: c.rt.EventSink, Messages: c.lcPoll.messages,
			Queue: p.queue, KeepWarm: p.keepWarm, Loss: p.loss, Nudges: p.nudges, Reconcile: p.reconcile,
			Progress: c.lcPoll.progress, Claims: p.claims, Owed: p.owed, Tools: p.tools,
			Quotas: p.quotas, QuotaIDs: p.quotaIDs, Limits: p.limits, Agy: w.unported, Notices: p.notices,
			Permission: w.unported, Asks: w.unported, LimitHits: w.unported, APIErrors: w.unported,
			Statusline: w.unported, Background: w.unported,
		}),
		Interrupts: p.interrupts, TurnClose: c.rt.TurnClose,
		Compacting: w.compacting, Paused: w.paused, AgyBusy: p.agyBusy, Relays: p.relays,
		CacheClock: p.cacheClock, AgyCompactions: w.agyCompactions, Sessions: p.sessions,
	})
	env := transcript.Env{Store: c.store, Relay: p.relays, H: observewire.NewTranscriptHost(observewire.TranscriptDeps{
		Clients: clients, Roots: *w.roots, Homes: p.hostHomes, Exec: c.rt.HostExec, Probe: c.rt.PaneProbe,
		Sink: c.rt.EventSink, Messages: c.lcPoll.messages, Loss: p.loss, Queue: p.queue, Nudges: p.nudges,
		Echoes: obsEchoes{c.store}, Child: w.unported, CacheClock: p.cacheClock, Agy: w.unported,
	})}
	return &obsRuntime{tracker: tracker, processor: processor, transcript: env}
}

func (h *obsHooks) ProcessFor(ctx context.Context, body hookrecv.HookBody, eventID *string) error {
	rt, err := h.runtime()
	if err != nil {
		return err
	}
	return rt.processor.ProcessFor(ctx, body, eventID)
}

func (h *obsHooks) ProcessLocked(ctx context.Context, guard ports.BotLockGuard, body hookrecv.HookBody) error {
	rt, err := h.runtime()
	if err != nil {
		return err
	}
	return rt.processor.ProcessLocked(ctx, guard, body)
}

func (h *obsHooks) ClaudeWorkingReport(ctx context.Context, run db.Run) (observed.Report, error) {
	rt, err := h.runtime()
	if err != nil {
		return observed.ReportUnknown, err
	}
	return rt.tracker.ClaudeWorkingReport(ctx, run)
}
