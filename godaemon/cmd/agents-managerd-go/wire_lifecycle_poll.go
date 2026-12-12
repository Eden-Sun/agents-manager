package main

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"sync"
	"time"

	apibotrt "github.com/Eden-Sun/agents-manager/godaemon/internal/apibot/runtime"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/compacting"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/agybusy"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/codexrollout"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/judge"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/lateproof"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/limitbanner"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/messages"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/poller"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/runwire"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/spoolreplay"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/stuckturns"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/unsentdraft"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/probews"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/transcriptread"
)

type lifecyclePollWiring struct {
	messages   *messages.Service
	progress   *poller.Service
	fallback   *poller.Fallbacker
	timers     *poller.FallbackTimers
	banners    *limitbanner.Table
	agyBusy    *agybusy.Tracker
	stall      *poller.StallWatch
	external   *poller.ExternalTurns
	hookless   *poller.Hookless
	unsent     *unsentdraft.Checker
	stuck      *stuckturns.Service
	judge      *judge.Service
	judgeSweep *judge.Sweeper
	collisions *judge.CollisionSpawner
	judgePort  pollJudge
	spool      *spoolreplay.Replayer
	probes     *probews.Registry
}

var pollGaps = map[string]string{
	"stuckturns.Host.CodexExactReply": "等 cut：codexrollout 的 app-server 來源要起 codex 行程，影子模式不起；未接時改看 rollout 與畫面",
	"runwire.Peers.CodexHistory":      "等 cut：同 CodexExactReply",
	"runwire.Peers.DismissCompletion": "等 life L10：介面沒有帶 client，送不到指定的 pane；unsentdraft 與 stall 走 sendwire 的 Delivery",
	"relay.OnCompletedTurn":           "等 life：background_jobs::refresh 的 Go 實作要指派 c.lcRun.peers.RefreshBackgroundJobs（見 pendingRelaySweepInputs）；不知道背景工作還在不在跑，不能通知 parent 已完成",
	"probews.Registry":                "等 misc：wire_runners_quota.go 另建一顆 probews.Registry，要改用 c.lcPoll.probes，兩邊登記的 workspace 才一致",
}

type pollGapError struct{ name string }

func (e pollGapError) Error() string { return "lifecycle poll 尚未接線：" + e.name }

func (pollGapError) Unwrap() error { return runwire.ErrNotWired }

var pollGapWarned sync.Map

func pollGap(name string) error {
	if _, loaded := pollGapWarned.LoadOrStore(name, true); !loaded {
		slog.Warn("接線缺口：lifecycle poll", "method", name, "reason", pollGaps[name])
	}
	return pollGapError{name: name}
}

func init() {
	i := slices.IndexFunc(domains, func(d domain) bool { return d.name == "apibot" })
	wire := domains[i].wire
	domains[i].wire = func(c *core) error {
		if err := wire(c); err != nil {
			return err
		}
		c.apibot.peers.Messages = func() apibotrt.MessageEmitter { return c.lcPoll.messages }
		return nil
	}
}

func wireLifecyclePoll(c *core) error {
	w := &c.lcPoll
	msgs, err := messages.New(messages.Deps{
		Store: c.store, Bus: c.bus, Turns: c.turns, Status: pollStatus{c}, Hooks: pollMessageHooks{c},
		Clock: c.rt.Clock, Tasks: c.rt.BgTasks,
	})
	if err != nil {
		return err
	}
	w.messages = msgs
	w.banners = limitbanner.NewTable()
	w.agyBusy = agybusy.New(c.store, c.rt.Clock, pollHeld{c})
	w.probes = probews.New(c.rt.Clock, c.rt.LocalFS)
	w.probes.Init(context.Background(), c.rt.RuntimeMeta.DataDir())
	w.judge = judge.New(c.store, c.rt.JudgeLLM, c.rt.Clock)
	w.judgeSweep = judge.NewSweeper(w.judge)
	w.judgePort = pollJudge{c}
	w.collisions = judge.NewCollisionSpawner(w.judge, c.rt.BgTasks, w.judgePort.config)
	state := poller.StoreState{Store: c.store}
	w.fallback = poller.NewFallbacker(poller.FallbackDeps{
		DB: c.store, Parser: c.rt.CaptureParser, Banners: w.banners, Close: pollTurnClose{c}, Host: pollFallback{c},
		Now: c.rt.Clock.Now, Files: c.rt.LocalFS, Rollouts: codexrollout.NewScanner(c.rt.LocalFS, c.rt.Clock),
		CodexHome: c.lcObs.roots.CodexHome,
	})
	w.progress = poller.New(poller.Deps{
		Clock: c.rt.Clock, Locks: c.rt.BotLock, Tasks: c.rt.BgTasks, State: state,
		Screen: poller.Screens{Parser: c.rt.CaptureParser}, Observed: pollObserved{c}, Fallback: w.fallback, Effects: pollEffects{c},
		Pollers: poller.NewProgressPollers(), Emitted: poller.NewProgressEmitted(),
		Interval: func(ports.RunID) time.Duration { return poller.ProgressInterval },
	})
	w.timers = poller.NewFallbackTimers(poller.FallbackTimerDeps{
		Clock: c.rt.Clock, Locks: c.rt.BotLock, Tasks: c.rt.BgTasks, Gens: c.state.FallbackTimers,
		State: state, Fallback: w.fallback, Host: pollTimerHost{c},
	})
	w.unsent = unsentdraft.New(unsentdraft.Deps{
		DB: c.store, Host: pollDraftHost{c}, Now: db.Now,
		Echo: func(ctx context.Context, turn ports.TurnID) ([]string, error) {
			return poller.TurnEchoTexts(ctx, c.store, turn)
		},
	})
	w.stuck = stuckturns.New(stuckturns.Deps{
		Store: c.store, Clock: c.rt.Clock, Locks: c.rt.BotLock, Files: c.rt.LocalFS, Tasks: c.rt.BgTasks,
		Host: pollStuckHost{c}, House: pollHousekeeping{c},
	})
	c.wirePollStall(state)
	c.wirePollExternal(state)
	instance, _, err := instanceSlug(c.rt.RuntimeMeta.DataDir())
	if err != nil {
		return err
	}
	w.spool = spoolreplay.New(c.lifetime(), spoolreplay.Deps{
		DB: c.store, FS: c.rt.LocalFS, Exec: c.rt.HostExec, Hosts: pollSpoolHosts{c}, Locks: c.rt.BotLock,
		Clock: c.rt.Clock, Bg: c.rt.BgTasks, Process: c.lcObs.hooks, Wake: c.wakeHookInbox,
		DataDir: c.rt.RuntimeMeta.DataDir(), Instance: instance,
	})
	c.loops = append(c.loops,
		loop{name: "stuck-turn-sweeper", run: w.stuck.SweepLoop},
		loop{name: "hook-spool-scanner", run: w.spool.RunScanner},
	)
	c.assignPollRunPeers()
	c.assignPollObservePeers()
	c.assignPollSendPeers()
	c.assignPollEvents()
	return nil
}

func (c *core) wakeHookInbox() {
	if rt := c.events.runtime; rt != nil && rt.worker != nil {
		rt.worker.Wake()
	}
}

func (c *core) assignPollRunPeers() {
	p, w := c.lcRun.peers, &c.lcPoll
	effects, house := pollEffects{c}, pollHousekeeping{c}
	p.Messages = func() *messages.Service { return w.messages }
	p.Idle = func() runwire.IdleObserver { return w.stuck.Timers() }
	p.Poller = func() *poller.Service { return w.progress }
	p.PollerObserved = func() poller.Observed { return pollObserved{c} }
	p.AgyBusy = func() *agybusy.Tracker { return w.agyBusy }
	p.Compacting = func() *compacting.Tracker { return c.lcObs.compacting }
	p.TranscriptRoots = func(bot db.Bot) transcriptread.Roots { return c.lcObs.roots.For(bot) }
	p.ChildDoneAfterCompletedTurn = pollMessageHooks{c}.ChildDoneAfterCompletedTurn
	p.ScheduleDeferredLive = pollMessageHooks{c}.ScheduleDeferredLive
	p.IsProbeWorkspace = c.probeSessions().IsProbeWorkspace
	p.JudgeKeyReady = w.judgePort.KeyReady
	p.QuestionPending = w.judgePort.QuestionPending
	p.BeforeIdleClose = w.unsent.BeforeIdleClose
	p.SweepDeadPanes = house.SweepDeadPanes
	p.RetainRuns = house.RetainRuns
	p.SweepChildAlerts = house.SweepChildAlerts
	p.ClearTurnError = effects.ClearTurnError
	p.ObserveClaudeScreen = effects.ObserveClaudeScreen
	p.ObserveCompaction = effects.ObserveCompaction
	p.CaptureUsageNotices = effects.CaptureUsageNotices
	p.TryFallback = w.fallback.TryFallback
	p.WakeHookInbox = c.wakeHookInbox
}

func (c *core) assignPollObservePeers() {
	p, w := c.lcObs.peers, &c.lcPoll
	p.mu.Lock()
	defer p.mu.Unlock()
	p.messages = w.messages
	p.progress = w.progress
	p.claims = w.judgePort
	p.limits = pollLimits{c}
	p.agyBusy = w.agyBusy
}

func (c *core) assignPollSendPeers() {
	p, w := &c.lcSend.peers, &c.lcPoll
	p.Messages = w.messages
	p.AgyBusy = w.agyBusy
	p.ArmProgress = w.progress.ArmProgress
	p.IsScreenBusy = func(text string) bool { return poller.IsScreenBusy(c.rt.CaptureParser, text) }
	p.LocalTranscriptAllowed = c.lcObs.roots.LocalTranscriptAllowed
	p.CodexHome = c.lcObs.roots.CodexHome
	p.HasHookActivity = func(ctx context.Context, bot ports.BotID, since string, turn ports.TurnID) bool {
		return lateproof.HasHookActivity(ctx, c.store, bot, since, turn)
	}
}

func (c *core) assignPollEvents() {
	in, w := &c.events.in, &c.lcPoll
	in.TurnChanged = w.messages.TurnChanged
	in.RemoteDrain = w.spool
	in.Fallback = w.timers
	in.WantsReconcile = func(ctx context.Context, host, session string, data map[string]any) bool {
		return messages.DetectionWantsReconcile(ctx, c.probeSessions(), host, session, data)
	}
}

type probeSocketer interface {
	ProbeSocket(ctx context.Context, fence ports.HostFence, session ports.SessionID) (string, error)
}

func (c *core) probeSessions() probews.Sessions {
	return probews.Sessions{Registry: c.lcPoll.probes, SocketOf: func(ctx context.Context, host ports.HostID, session ports.SessionID) (string, bool) {
		p, ok := c.rt.HerdrPort.(probeSocketer)
		if !ok {
			return "", false
		}
		fence, err := c.hosts.auth.Fence(ctx, host)
		if err != nil || fence == nil {
			return "", false
		}
		socket, err := p.ProbeSocket(ctx, *fence, session)
		return socket, err == nil && socket != ""
	}}
}

type pollStatus struct{ c *core }

func (s pollStatus) BotStatusChanged(ctx context.Context, bot ports.BotID) error {
	if s.c.rt.EventSink == nil {
		return ports.NewPortError(ports.PortUnavailable, "event sink is not wired")
	}
	return s.c.rt.EventSink.BotStatusChanged(ctx, bot)
}

func (s pollStatus) emit(ctx context.Context, bot ports.BotID) {
	if err := s.BotStatusChanged(ctx, bot); err != nil {
		slog.Warn("bot_status not emitted", "bot", bot, "error", err)
	}
}

type pollMessageHooks struct{ c *core }

func (h pollMessageHooks) ChildDoneAfterCompletedTurn(turn ports.TurnID) {
	d := h.c.api.relay.deps
	if d == nil || h.c.lcRun.peers.RefreshBackgroundJobs == nil {
		_ = pollGap("relay.OnCompletedTurn")
		return
	}
	d.OnCompletedTurn(h.c.lifetime(), turn)
}

func (h pollMessageHooks) ScheduleFlushQueued(bot ports.BotID) {
	h.c.lcSend.send.Queue.ScheduleFlushQueued(bot)
}

func (h pollMessageHooks) ScheduleDeferredLive(bot ports.BotID) {
	h.c.lcSend.send.Deferred.Schedule(h.c.lifetime(), bot)
}

type pollHeld struct{ c *core }

func (h pollHeld) RetainRuns(active []ports.RunID) {
	if s := h.c.lcSend.send; s != nil {
		s.Held.RetainRuns(active)
	}
}

type pollTurnClose struct{ c *core }

var errPollTurnClose = errors.New("rt.TurnClose is not wired")

func (t pollTurnClose) PortMode() ports.Mode { return t.c.rt.Mode }

func (t pollTurnClose) TurnCloseFence(ctx context.Context, bot ports.BotID) (*ports.HostFence, error) {
	if t.c.rt.TurnClose == nil {
		return nil, errPollTurnClose
	}
	return t.c.rt.TurnClose.TurnCloseFence(ctx, bot)
}

func (t pollTurnClose) TurnCloseAuthFailure(ctx context.Context, bot ports.BotID, fence *ports.HostFence) error {
	if t.c.rt.TurnClose == nil {
		return errPollTurnClose
	}
	return t.c.rt.TurnClose.TurnCloseAuthFailure(ctx, bot, fence)
}

func (t pollTurnClose) TurnCloseOK(ctx context.Context, bot ports.BotID, fence *ports.HostFence) error {
	if t.c.rt.TurnClose == nil {
		return errPollTurnClose
	}
	return t.c.rt.TurnClose.TurnCloseOK(ctx, bot, fence)
}

func (t pollTurnClose) TurnCloseClearLimit(ctx context.Context, bot ports.BotID) error {
	if t.c.rt.TurnClose == nil {
		return errPollTurnClose
	}
	return t.c.rt.TurnClose.TurnCloseClearLimit(ctx, bot)
}
