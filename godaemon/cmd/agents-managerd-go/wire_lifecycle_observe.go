package main

import (
	"context"
	"errors"
	"log/slog"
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
		slog.Warn("接線缺口：lifecycle observe 需要的服務還沒接進來，走保守預設", "peer", name, "owner", obsFallbackNotes[name])
	}
}

var errObsNotWired = errors.New("lifecycle observe 尚未接齊")

type obsHooks struct {
	c  *core
	mu sync.Mutex
	rt *obsRuntime

	fallbackMu     sync.Mutex
	fallbackQuotas *quota.Store
	fallbackBusy   *agybusy.Tracker
	fallbackRelays *agentrelay.Store
}

var obsRequired = []string{"queue", "nudges", "owed", "keepWarm", "cacheClock", "loss", "interrupts", "background", "alerts", "rt.EventSink", "rt.TurnClose", "rt.PaneProbe", "lcPoll"}

func (h *obsHooks) runtime() (*obsRuntime, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.rt != nil {
		return h.rt, nil
	}
	r := h.resolve()
	var open []string
	for _, name := range obsRequired {
		if _, gap := r.missing[name]; gap {
			open = append(open, name)
		}
	}
	if len(open) != 0 {
		obsPeerMissing("runtime:" + strings.Join(open, ","))
		return nil, errors.Join(errObsNotWired, errors.New("缺 "+strings.Join(open, "、")))
	}
	h.rt = h.build(r)
	return h.rt, nil
}

func (h *obsHooks) build(r obsResolved) *obsRuntime {
	c, w := h.c, h.c.lcObs
	clients := observewire.RunClients{Store: c.store, Hosts: r.hosts, Sessions: r.sessions, Herdr: c.rt.HerdrPort}
	tracker := observed.New(observed.Deps{
		Store: c.store, Clock: c.rt.Clock, Locks: c.rt.BotLock,
		Host: observewire.NewObservedHost(observewire.ObservedDeps{
			Clients: clients, Sink: c.rt.EventSink, Queue: r.queue,
			Background: r.background, Blocked: r.blocked, Alerts: r.alerts,
		}),
		Screen: w.screen, Compacting: w.compacting, Interrupt: stop.InterruptNote,
	})
	own := h.build2540(r, tracker)
	processor := hookproc.New(hookproc.Deps{
		DB: c.store, Clock: c.rt.Clock, Files: c.rt.LocalFS, Locks: c.rt.BotLock, Sink: c.rt.EventSink,
		Host: observewire.NewHookHost(observewire.HookDeps{
			Roots: *w.roots, Hosts: r.hosts, Sink: c.rt.EventSink, Messages: c.lcPoll.messages,
			Queue: r.queue, KeepWarm: r.keepWarm, Loss: r.loss, Nudges: r.nudges, Reconcile: r.reconcile,
			Progress: c.lcPoll.progress, Claims: r.claims, Owed: r.owed, Tools: r.tools,
			Quotas: r.quotas, QuotaIDs: r.quotaIDs, Limits: r.limits, Agy: w.unported, Notices: r.notices,
			Permission: own.permission, Asks: own.asks, LimitHits: own.limitHits, APIErrors: own.apiErrors,
			Statusline: own.statusline, Background: own.background,
		}),
		Interrupts: r.interrupts, TurnClose: c.rt.TurnClose,
		Compacting: w.compacting, Paused: w.paused, AgyBusy: r.agyBusy, Relays: r.relays,
		CacheClock: r.cacheClock, AgyCompactions: w.agyCompactions, Sessions: r.sessions,
	})
	env := transcript.Env{Store: c.store, Relay: r.relays, H: observewire.NewTranscriptHost(observewire.TranscriptDeps{
		Clients: clients, Roots: *w.roots, Homes: r.hostHomes, Exec: c.rt.HostExec, Probe: c.rt.PaneProbe,
		Sink: c.rt.EventSink, Messages: c.lcPoll.messages, Loss: r.loss, Queue: r.queue, Nudges: r.nudges,
		Echoes: obsEchoes{c.store}, Child: own.child, CacheClock: r.cacheClock, Agy: w.unported,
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
