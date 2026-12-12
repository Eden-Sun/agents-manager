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
	"poller.Observed.Begin":                "W1C #2520：observed.Tracker.Observe 的 token 是未匯出型別 stamp，外部組不出來；Begin 回 nil、輪詢不校正 pane 狀態，等 observed 匯出收 any 的入口",
	"poller.FallbackHost.SettleTranscript": "W1C #2520：c.lcObs.hooks 的 transcript.Env 要 obsRequired 接齊才建得起來；未齊前視為紀錄讀不到、改看畫面",
	"poller.FallbackHost.CodexScreenNote":  "W1C #2520：判斷是不是自己排的壓縮要 hook host，obsRequired 接齊才建得起來；未齊前回明確錯誤",
	"poller.FallbackHost.CodexResume":      "W1C #2520：transcript.Host.ConsumeResume 要 obsRequired 接齊；未齊前不補綁 native_session_id，免得漏記接回結果",
	"poller.FallbackTimerHost.Hookless":    "L4：capture_hookless_turn_locked 尚無 Go 實作，畫面上的無 hook 回合不收",
	"poller.FallbackTimerHost.AskAnswers":  "W1C #2520：c.lcObs.hooks 的 askanswers.Service 要 obsRequired 接齊才建得起來；未齊前備援收回合後不補記提問答案",
	"stuckturns.Host.CodexExactReply":      "codexrollout 的 app-server source 要起 codex 行程，shadow 不接；改用 rollout 與畫面",
	"judge.Sweeper.Tick":                   "W3 #2522：由 supervisor controller 的 tick 呼叫，尚未接 c.lcPoll.judgeSweep",
	"judge.CollisionSpawner":               "W3 #2522／#2544：派工與 ledger 路由尚未呼叫 c.lcPoll.collisions",
	"runwire.Peers.DismissCompletion":      "L10：介面沒有帶 client，送不到指定的 pane；unsentdraft 改走 sendwire 的 Delivery",
	"runwire.Peers.CodexHistory":           "codexrollout 的 app-server source 要起 codex 行程，shadow 不接",
	"sendwire.Ext.ArmStall":                "L4：arm_stall／resend 尚無 Go 實作",
	"sendwire.Ext.Observed":                "W1C #2520：observed.Tracker 是 c.lcObs.hooks 晚建的實例，Ext 只收指標，沒有晚綁定的入口",
	"relay.OnCompletedTurn":                "c.lcRun.peers.RefreshBackgroundJobs 沒有人指派（見 pendingRelaySweepInputs）：不知道背景工作還在不在跑，不能通知 parent 已完成",
	"judge.Service":                        "wire_api_pending.go 另建一顆 judge.Service；要改用 c.lcPoll.judge，保險絲計數才不會分兩份",
	"probews.Registry":                     "W2 #2521：額度與模型探測要用 c.lcPoll.probes 這一顆登記 workspace，尚未接",
	"spoolreplay.Deps.Instance":            "RuntimeMeta 沒有 instance slug，先用預設實例",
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
	w.spool = spoolreplay.New(c.lifetime(), spoolreplay.Deps{
		DB: c.store, FS: c.rt.LocalFS, Exec: c.rt.HostExec, Hosts: pollSpoolHosts{c}, Locks: c.rt.BotLock,
		Clock: c.rt.Clock, Bg: c.rt.BgTasks, Process: c.lcObs.hooks, Wake: c.wakeHookInbox,
		DataDir: c.rt.RuntimeMeta.DataDir(),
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
