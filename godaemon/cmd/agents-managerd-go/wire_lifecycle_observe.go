package main

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"sync"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/agentrelay"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/agy/statusline"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/agylive"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/compacting"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/agybusy"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/askanswers"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/backgroundhook"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/hookproc"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/hookrecv"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/observed"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/observewire"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/statuslinemodel"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/stop"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/transcript"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/quota"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/sessionpaused"
)

type obsRuntime struct {
	tracker    *observed.Tracker
	processor  *hookproc.Processor
	transcript transcript.Env
	asks       *askanswers.Service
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
	hookJobs       *backgroundhook.Snapshots
	background     *backgroundhook.Hook
	statusline     *statuslinemodel.Service
	child          obsChild
	agyWindow      obsAgyWindow
}

func wireLifecycleObserve(c *core) error {
	c.rt.CaptureParser = observewire.NewCaptureParser(c.rt.Mode)
	c.bgCounts = c.lcRun.counts
	hookJobs := backgroundhook.New(c.rt.Clock)
	c.lcRun.peers.HookDetails = hookJobs.HookDetails
	io := liveIO{c: c}
	peers := &obsPeers{remoteHomes: obsCachedHomes{c.hosts.auth}}
	unported := observewire.NewUnported()
	roots := &observewire.RootDeps{
		Store: c.store, Files: c.rt.LocalFS,
		Identities: obsIdentities{peers}, Remote: obsRemoteHomes{peers},
	}
	c.rt.Transcripts = observewire.NewTranscriptAccess(c.rt.Mode, *roots)
	c.lcObs = lifecycleObserveWiring{
		unported:       unported,
		compacting:     compacting.New(),
		paused:         sessionpaused.New(),
		agyCompactions: statusline.NewCompactions(),
		screen:         observewire.NewObservedScreen(c.rt.CaptureParser),
		roots:          roots,
		peers:          peers,
		hooks:          &obsHooks{c: c},
		hookJobs:       hookJobs,
		background: backgroundhook.NewHook(backgroundhook.Deps{
			Snapshots: hookJobs, Counts: c.bgCounts, Status: io.emitStatus, Services: c.residentServices, Tasks: c.rt.BgTasks,
		}),
		statusline: statuslinemodel.New(statuslinemodel.Deps{
			Store: c.store, EmitBotStatus: io.emitStatus,
			Agy: agylive.Store{DB: c.store, Emit: io.emit, EmitStat: io.emitStatus},
		}),
		child:     obsChild{io},
		agyWindow: obsAgyWindow{c.hosts.cfg},
	}
	c.events.in.HookProcessor = c.lcObs.hooks
	c.events.in.StatusProcessor = c.lcObs.hooks
	c.events.in.Receipt = c.lcObs.hooks
	return nil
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

var obsRequired = []string{
	"queue", "nudges", "owed", "keepWarm", "cacheClock", "loss", "interrupts", "background", "alerts",
	"messages", "progress", "rt.EventSink", "rt.TurnClose", "rt.PaneProbe",
}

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

func (h *obsHooks) clients(r obsResolved) observewire.RunClients {
	return observewire.RunClients{Store: h.c.store, Hosts: r.hosts, Sessions: r.sessions, Herdr: h.c.rt.HerdrPort}
}

func (h *obsHooks) observedDeps(r obsResolved) observewire.ObservedDeps {
	return observewire.ObservedDeps{
		Clients: h.clients(r), Sink: h.c.rt.EventSink, Queue: r.queue,
		Background: r.background, Blocked: r.blocked, Alerts: r.alerts,
	}
}

func (h *obsHooks) hookDeps(r obsResolved, tracker *observed.Tracker, asks *askanswers.Service) observewire.HookDeps {
	c, w := h.c, h.c.lcObs
	return observewire.HookDeps{
		Roots: *w.roots, Hosts: r.hosts, Sink: c.rt.EventSink, Messages: r.messages,
		Queue: r.queue, KeepWarm: r.keepWarm, Loss: r.loss, Nudges: r.nudges, Reconcile: r.reconcile,
		Progress: r.progress, Claims: r.claims, Owed: r.owed, Tools: r.tools,
		Quotas: r.quotas, QuotaIDs: r.quotaIDs, Limits: r.limits, Agy: w.agyWindow, Notices: r.notices,
		Permission: tracker, Asks: asks, LimitHits: c.lcErr.marks, APIErrors: c.lcErr.nudges,
		Statusline: w.statusline, Background: w.background,
	}
}

func (h *obsHooks) transcriptDeps(r obsResolved) observewire.TranscriptDeps {
	c, w := h.c, h.c.lcObs
	return observewire.TranscriptDeps{
		Clients: h.clients(r), Roots: *w.roots, Homes: r.hostHomes, Exec: c.rt.HostExec, Probe: c.rt.PaneProbe,
		Sink: c.rt.EventSink, Messages: r.messages, Loss: r.loss, Queue: r.queue, Nudges: r.nudges,
		Child: w.child, CacheClock: r.cacheClock, Agy: w.agyWindow,
	}
}

func (h *obsHooks) build(r obsResolved) *obsRuntime {
	c, w := h.c, h.c.lcObs
	tracker := observed.New(observed.Deps{
		Store: c.store, Clock: c.rt.Clock, Locks: c.rt.BotLock,
		Host:   observewire.NewObservedHost(h.observedDeps(r)),
		Screen: w.screen, Compacting: w.compacting, Interrupt: stop.InterruptNote,
	})
	asks := askanswers.New(askanswers.Deps{
		Store: c.store, Sink: c.rt.EventSink, Clock: c.rt.Clock, FS: c.rt.LocalFS,
		LocalTranscriptAllowed: w.roots.LocalTranscriptAllowed,
		HostEpoch: func(ctx context.Context, bot db.Bot) (int64, bool) {
			return observewire.AdmittedEpoch(ctx, *w.roots, r.hosts, bot)
		},
	})
	processor := hookproc.New(hookproc.Deps{
		DB: c.store, Clock: c.rt.Clock, Files: c.rt.LocalFS, Locks: c.rt.BotLock, Sink: c.rt.EventSink,
		Host:       observewire.NewHookHost(h.hookDeps(r, tracker, asks)),
		Interrupts: r.interrupts, TurnClose: c.rt.TurnClose,
		Compacting: w.compacting, Paused: w.paused, AgyBusy: r.agyBusy, Relays: r.relays,
		CacheClock: r.cacheClock, AgyCompactions: w.agyCompactions, Sessions: r.sessions,
	})
	env := transcript.Env{Store: c.store, Relay: r.relays, H: observewire.NewTranscriptHost(h.transcriptDeps(r))}
	return &obsRuntime{tracker: tracker, processor: processor, transcript: env, asks: asks}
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
