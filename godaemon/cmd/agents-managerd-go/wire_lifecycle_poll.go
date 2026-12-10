package main

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/eventbus"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/keyfile"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/hookrecv"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/judge"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/lcaux"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/live"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/messages"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/poller"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/queue"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/spoolreplay"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/stuckturns"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/transcript"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/turnerror"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lowpriority"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/pendingquestion"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

type lifecyclePollWiring struct {
	messages   *messages.Service
	codexLive  *live.Runtime
	relay      *live.Relay
	judge      *judge.Service
	judgeSweep *judge.Sweeper
	collisions *judge.CollisionSpawner
	stuck      *stuckturns.Service
	progress   *poller.Service
	spool      *spoolreplay.Replayer
	turns      *eventbus.TurnBus
	alerts     *lcaux.AlertState
	peers      *pollPeers
}

type pollQueue interface {
	ScheduleFlushQueued(bot ports.BotID)
	FlushQueuedLocked(ctx context.Context, guard ports.BotLockGuard) error
	RevokeAllOrphanedQueuedTurns(ctx context.Context) []ports.TurnID
	MarkRunExited(ctx context.Context, runID ports.RunID, reason string) (queue.RunExit, *queue.ExitProof)
}

type pollChildDone interface {
	OnCompletedTurn(ctx context.Context, turnID string)
	ChildDoneSweep(ctx context.Context) int
}

type pollHosts interface {
	SessionForHost(ctx context.Context, host string) (string, bool)
	ConnectedRemotes(ctx context.Context) []string
}

type pollPeers struct {
	mu          sync.RWMutex
	queue       pollQueue
	childDone   pollChildDone
	hosts       pollHosts
	processor   spoolreplay.Processor
	deadPanes   func(ctx context.Context)
	deferred    func(bot ports.BotID)
	hookWake    func()
	judgeConfig func(ctx context.Context) judge.Config
	judgeKey    func(ctx context.Context) string
	alertSend   lcaux.AlertDeliveryPort
}

func (p *pollPeers) get() pollPeers {
	p.mu.RLock()
	defer p.mu.RUnlock()
	return pollPeers{queue: p.queue, childDone: p.childDone, hosts: p.hosts, processor: p.processor,
		deadPanes: p.deadPanes, deferred: p.deferred, hookWake: p.hookWake, judgeConfig: p.judgeConfig, judgeKey: p.judgeKey, alertSend: p.alertSend}
}

var pollGaps = map[string]string{
	"stuckturns.Host.LocalTranscriptAllowed": "transcriptread.Roots 的 App 實作（Rust AppTranscriptRoots）未移植",
	"stuckturns.Host.CodexExactReply":        "codexrollout.CodexHistoryHost 的 App 實作未接（W1A transcript／codexrollout）",
	"stuckturns.Host.CodexHome":              "Rust lifecycle::codex_home（tools／identity 環境）未移植",
	"stuckturns.Host.AgyHolds":               "Rust unsent_draft::read_screen＋agy_busy::should_hold 未移植",
	"stuckturns.Host.BeforeIdleClose":        "unsentdraft.Checker 已移植；Host 的 DismissCodexCompletion（go/2470c delivery.Services）併入後接上",
	"stuckturns.Housekeeping.RetainRuns":     "idle_sleep::retain_runs（W3 supervisor）未接",
	"poller.Effects.ObserveCompaction":       "compacting.Tracker 單一實例未在 core",
	"poller.Effects.CaptureUsageNotices":     "poller.CaptureCodexUsageNotices 已移植；NoticeHost 的 MarkCodexLimitHit（turn_error::mark_codex_limit_hit）未移植，未接前不動回合",
	"poller.Observed":                        "observed.Tracker（W1C）未接",
	"poller.Fallback.TryFallback":            "poller.Fallbacker 已移植；FallbackHost（codex session refresh、transcript settle、limit mark）未齊，未接前不結案",
	"live.RelayHooks.DismissCompletion":      "Rust delivery::dismiss_codex_completion 未移植",
	"judge.QuestionPending.remote":           "遠端 run 的 claude_child_log::pending_tail 未移植",
	"lifecycle_poll.domain":                  "W0 沒有 lifecycle_poll 領域與 core.lcPoll 欄位",
	"lifecycle_poll.turnBus":                 "eventbus.TurnBus 單一實例應由 W0 放進 core",
	"spoolreplay.Deps.Instance":              "RuntimeMeta 沒有 instance slug，先用預設實例",
}

var errPollGap = errors.New("not wired yet")

var pollGapWarned sync.Map

func pollGap(name string) {
	if _, loaded := pollGapWarned.LoadOrStore(name, true); !loaded {
		slog.Warn("接線缺口：這個介面方法還沒有實作，走保守預設", "method", name, "reason", pollGaps[name])
	}
}

func pollPeerMissing(name string) {
	if _, loaded := pollGapWarned.LoadOrStore("peer:"+name, true); !loaded {
		slog.Warn("接線缺口：別張單的服務還沒接進來，走保守預設", "peer", name)
	}
}

func wireLifecyclePoll(c *core) error {
	w, err := newLifecyclePoll(c)
	if err != nil {
		return err
	}
	c.lcPoll = *w
	return nil
}

func newLifecyclePoll(c *core) (*lifecyclePollWiring, error) {
	w := &lifecyclePollWiring{turns: eventbus.NewTurnBus(), alerts: lcaux.NewAlertState(), peers: &pollPeers{}}
	msgs, err := messages.New(messages.Deps{
		Store: c.store, Bus: c.bus, Turns: w.turns, Status: pollStatus{c}, Hooks: pollMessageHooks{w},
		Clock: c.rt.Clock, Tasks: c.rt.BgTasks,
	})
	if err != nil {
		return nil, err
	}
	w.messages = msgs
	w.codexLive = live.NewRuntime(c.store, pollLiveEmitter{c})
	w.judge = judge.New(c.store, c.rt.JudgeLLM, c.rt.Clock)
	w.judgeSweep = judge.NewSweeper(w.judge)
	w.collisions = judge.NewCollisionSpawner(w.judge, c.state, w.judgeConfig)
	w.progress = poller.New(poller.Deps{
		Clock: c.rt.Clock, Locks: c.rt.BotLock, Tasks: c.rt.BgTasks,
		State:    poller.StoreState{Store: c.store},
		Screen:   poller.Screens{Parser: c.rt.CaptureParser},
		Observed: pollObserved{}, Fallback: pollFallback{}, Effects: pollEffects{c: c, w: w},
		Pollers: poller.NewProgressPollers(), Emitted: poller.NewProgressEmitted(),
		Interval: func(ports.RunID) time.Duration { return poller.ProgressInterval },
	})
	w.relay = live.NewRelay(c.store, pollRelayHooks{c: c, w: w})
	w.stuck = stuckturns.New(stuckturns.Deps{
		Store: c.store, Clock: c.rt.Clock, Locks: c.rt.BotLock, Files: c.rt.LocalFS, Tasks: c.rt.BgTasks,
		Host: pollStuckHost{c: c, w: w}, House: pollHousekeeping{c: c, w: w},
	})
	w.spool = spoolreplay.New(c.lifetime(), spoolreplay.Deps{
		DB: c.store, FS: c.rt.LocalFS, Exec: c.rt.HostExec, Hosts: pollSpoolHosts{c: c, w: w}, Locks: c.rt.BotLock,
		Clock: c.rt.Clock, Bg: c.rt.BgTasks, Process: pollSpoolProcessor{w}, Wake: w.wakeHookInbox,
		DataDir: c.rt.RuntimeMeta.DataDir(),
	})
	c.loops = append(c.loops, loop{name: "stuck-turn-sweeper", run: w.stuck.SweepLoop})
	return w, nil
}

func pollSpoolScanner(c *core) func(context.Context) {
	return func(ctx context.Context) {
		if c.lcPoll.spool == nil {
			slog.Warn("hook spool scanner: spoolreplay 沒有建起來，不掃")
			return
		}
		c.lcPoll.spool.RunScanner(ctx)
	}
}

func (w *lifecyclePollWiring) judgeConfig(ctx context.Context) judge.Config {
	if f := w.peers.get().judgeConfig; f != nil {
		return f(ctx)
	}
	pollPeerMissing("judge config")
	return judge.Config{}
}

func (w *lifecyclePollWiring) wakeHookInbox() {
	if f := w.peers.get().hookWake; f != nil {
		f()
		return
	}
	pollPeerMissing("hook inbox wake")
}

func (w *lifecyclePollWiring) judgeDeps(c *core) pollJudgeDeps { return pollJudgeDeps{c: c, w: w} }

type pollStatus struct{ c *core }

func (s pollStatus) BotStatusChanged(ctx context.Context, bot ports.BotID) error {
	if s.c.rt.EventSink == nil {
		pollPeerMissing("EventSink")
		return ports.NewPortError(ports.PortUnavailable, "event sink is not wired")
	}
	return s.c.rt.EventSink.BotStatusChanged(ctx, bot)
}

type pollMessageHooks struct{ w *lifecyclePollWiring }

func (h pollMessageHooks) ChildDoneAfterCompletedTurn(turn ports.TurnID) {
	p := h.w.peers.get()
	if p.childDone == nil {
		pollPeerMissing("relay child done")
		return
	}
	p.childDone.OnCompletedTurn(context.Background(), turn)
}

func (h pollMessageHooks) ScheduleFlushQueued(bot ports.BotID) {
	p := h.w.peers.get()
	if p.queue == nil {
		pollPeerMissing("queue")
		return
	}
	p.queue.ScheduleFlushQueued(bot)
}

func (h pollMessageHooks) ScheduleDeferredLive(bot ports.BotID) {
	p := h.w.peers.get()
	if p.deferred == nil {
		pollPeerMissing("deferred live")
		return
	}
	p.deferred(bot)
}

type pollLiveEmitter struct{ c *core }

func (e pollLiveEmitter) BotChanged(ctx context.Context, botID string) {
	if err := e.c.bus.Emit(ctx, eventbus.KindBotChanged, map[string]any{"bot_id": botID}); err != nil {
		slog.Warn("bot_changed not emitted", "bot", botID, "error", err)
	}
}

func (e pollLiveEmitter) BotStatus(ctx context.Context, botID string) {
	if err := pollStatus(e).BotStatusChanged(ctx, botID); err != nil {
		slog.Warn("bot_status not emitted", "bot", botID, "error", err)
	}
}

type pollJudgeDeps struct {
	c *core
	w *lifecyclePollWiring
}

var (
	_ judge.AskDeps       = pollJudgeDeps{}
	_ judge.CollisionDeps = pollJudgeDeps{}
	_ judge.ReportDeps    = pollJudgeDeps{}
	_ judge.StuckDeps     = pollJudgeDeps{}
)

func (d pollJudgeDeps) Emit(ctx context.Context, event string, payload map[string]any) {
	if err := d.c.bus.Emit(ctx, event, payload); err != nil {
		slog.Warn("judge event not emitted", "event", event, "error", err)
	}
}

func (d pollJudgeDeps) KeyReady(ctx context.Context) bool {
	f := d.w.peers.get().judgeKey
	if f == nil {
		pollPeerMissing("judge key file")
		return false
	}
	_, err := keyfile.Store{Files: d.c.rt.LocalFS}.ReadKey(ctx, f(ctx))
	return err == nil
}

func (d pollJudgeDeps) QuestionPending(ctx context.Context, bot db.Bot, run db.Run, tool string) bool {
	return pendingquestion.QuestionPending(ctx, pendingquestion.Deps{
		Store: d.c.store, Files: d.c.rt.LocalFS,
		Allowed: pollStuckHost(d).LocalTranscriptAllowed,
		Remote: func(context.Context, db.Bot, db.Run, string) (string, bool) {
			pollGap("judge.QuestionPending.remote")
			return "", false
		},
	}, bot, run, tool)
}

func (d pollJudgeDeps) InsertSystemMessage(ctx context.Context, conversationID, note string) error {
	_, err := d.w.messages.Insert(ctx, messages.NewMessage{ConversationID: conversationID, Role: "system", Content: note, Source: "system"})
	return err
}

func (d pollJudgeDeps) ReadPane(ctx context.Context, run db.Run, paneID, _ string) (string, bool, error) {
	cl, ok := pollClientForRun(ctx, d.c, run)
	if !ok {
		return "", false, nil
	}
	read, err := d.c.rt.HerdrPort.PaneRead(ctx, cl.fence, cl.session, paneID, ports.PaneReadVisible, 60)
	if err != nil {
		return "", false, err
	}
	return read.Text, true, nil
}

type pollClient struct {
	fence   ports.HostFence
	session ports.SessionID
}

func pollClientForRun(ctx context.Context, c *core, run db.Run) (pollClient, bool) {
	hr := c.rt.HostRuntime
	if hr == nil {
		pollPeerMissing("HostRuntime")
		return pollClient{}, false
	}
	var host string
	if err := c.store.Read(func(q db.CoreConn) (err error) {
		host, err = db.BotHost(ctx, q, run.BotID)
		return err
	}); err != nil || host == "" {
		return pollClient{}, false
	}
	fence, err := hr.CurrentFence(ctx, host)
	if err != nil || fence == nil {
		return pollClient{}, false
	}
	session := ""
	if run.HerdrSession != nil {
		session = strings.TrimSpace(*run.HerdrSession)
	}
	if session == "" {
		found, err := hr.SessionForBot(ctx, run.BotID, host)
		if err != nil || found == nil || *found == "" {
			return pollClient{}, false
		}
		session = *found
	}
	if ok, err := hr.IsConnected(ctx, *fence, session); err != nil || !ok {
		return pollClient{}, false
	}
	return pollClient{fence: *fence, session: session}, true
}

type pollPane struct {
	c  *core
	cl pollClient
}

func (p pollPane) Read(ctx context.Context, pane string, source ports.PaneReadSource, lines uint32) (poller.PaneRead, error) {
	r, err := p.c.rt.HerdrPort.PaneRead(ctx, p.cl.fence, p.cl.session, pane, source, lines)
	if err != nil {
		return poller.PaneRead{}, err
	}
	return poller.PaneRead{Text: r.Text}, nil
}

type pollEffects struct {
	c *core
	w *lifecyclePollWiring
}

func (e pollEffects) ClearTurnError(ctx context.Context, run ports.RunID, bot ports.BotID) error {
	return turnerror.Clear(ctx, e.c.store, e.BotStatusChanged, run, bot)
}

func (e pollEffects) ClientFor(ctx context.Context, run db.Run) (poller.Pane, error) {
	cl, ok := pollClientForRun(ctx, e.c, run)
	if !ok {
		return nil, ports.NewPortError(ports.PortUnavailable, "no herdr client for run "+run.ID)
	}
	return pollPane{c: e.c, cl: cl}, nil
}

func (e pollEffects) ObserveClaudeScreen(bot ports.BotID, text string) {
	lowpriority.ObserveScreen(string(bot), text, e.c.rt.Clock.Now())
}

func (e pollEffects) ObserveCompaction(context.Context, ports.RunID, string) bool {
	pollGap("poller.Effects.ObserveCompaction")
	return false
}

func (e pollEffects) BotStatusChanged(ctx context.Context, bot ports.BotID) {
	if err := (pollStatus{e.c}).BotStatusChanged(ctx, bot); err != nil {
		slog.Warn("bot_status not emitted", "bot", bot, "error", err)
	}
}

func (e pollEffects) CaptureUsageNotices(context.Context, ports.BotID, ports.RunID) error {
	pollGap("poller.Effects.CaptureUsageNotices")
	return errPollGap
}

func (e pollEffects) Emit(ctx context.Context, kind string, payload map[string]any) error {
	return e.c.bus.Emit(ctx, kind, payload)
}

type pollObserved struct{}

func (pollObserved) Begin(context.Context, db.Run, ports.TurnID) any {
	pollGap("poller.Observed")
	return nil
}

func (pollObserved) Observe(context.Context, any, ports.TurnID, string, string) error {
	pollGap("poller.Observed")
	return nil
}

func (pollObserved) Finish(context.Context, ports.RunID, ports.TurnID) (bool, error) {
	pollGap("poller.Observed")
	return false, nil
}

type pollFallback struct{}

func (pollFallback) TryFallback(context.Context, ports.RunID, *ports.TurnID) (bool, error) {
	pollGap("poller.Fallback.TryFallback")
	return false, errPollGap
}

type pollRelayHooks struct {
	c *core
	w *lifecyclePollWiring
}

func (h pollRelayHooks) LockBot(ctx context.Context, botID string) func() {
	g, err := h.c.rt.BotLock.LockBot(ctx, botID)
	if err != nil {
		return func() {}
	}
	return g.Unlock
}

func (h pollRelayHooks) EmitMessageAdded(ctx context.Context, botID string, m db.Message) {
	h.w.messages.EmitMessageAdded(ctx, botID, m)
}

func (h pollRelayHooks) TurnChanged(ctx context.Context, turnID string) {
	h.w.messages.EmitTurn(ctx, turnID)
}

func (h pollRelayHooks) ArmProgress(ctx context.Context, runID, botID, turnID string) {
	h.w.progress.ArmProgress(ctx, runID, botID, turnID)
}

func (h pollRelayHooks) MarkRunExited(ctx context.Context, runID, reason string) {
	p := h.w.peers.get()
	if p.queue == nil {
		pollPeerMissing("queue")
		return
	}
	p.queue.MarkRunExited(ctx, runID, reason)
}

func (h pollRelayHooks) SweepDeadPanes(ctx context.Context) {
	pollHousekeeping(h).SweepDeadPanes(ctx)
}

func (h pollRelayHooks) PaneGone(ctx context.Context, run db.Run) bool {
	return pollPaneGone(ctx, h.c, run)
}

func (h pollRelayHooks) ScreensFor(ctx context.Context, run db.Run) (live.Screens, string, bool) {
	if run.PaneID == nil || *run.PaneID == "" {
		return nil, "", false
	}
	cl, ok := pollClientForRun(ctx, h.c, run)
	if !ok {
		return nil, "", false
	}
	return pollScreens{c: h.c, cl: cl}, *run.PaneID, true
}

func (h pollRelayHooks) DismissCompletion(context.Context, string, string, string, string) (bool, error) {
	pollGap("live.RelayHooks.DismissCompletion")
	return false, errPollGap
}

func (h pollRelayHooks) SessionForHost(ctx context.Context, host string) (string, bool) {
	p := h.w.peers.get()
	if p.hosts == nil {
		pollPeerMissing("hosts")
		return "", false
	}
	return p.hosts.SessionForHost(ctx, host)
}

func (h pollRelayHooks) IsSlashCommand(text string) bool { return transcript.IsSlashCommand(text) }

const relayStyledRows = 80

type pollScreens struct {
	c  *core
	cl pollClient
}

func (s pollScreens) Read(ctx context.Context, pane string) (string, error) {
	r, err := s.c.rt.HerdrPort.PaneRead(ctx, s.cl.fence, s.cl.session, pane, ports.PaneReadVisible, 60)
	return r.Text, err
}

func (s pollScreens) ReadStyled(ctx context.Context, pane string) (live.Snapshot, error) {
	r, err := s.c.rt.HerdrPort.PaneReadANSI(ctx, s.cl.fence, s.cl.session, pane, ports.PaneReadVisible, relayStyledRows)
	if err != nil {
		return live.Snapshot{}, err
	}
	if r.PaneID != pane || r.Source != string(ports.PaneReadVisible) || r.Truncated {
		return live.Snapshot{}, ports.NewPortError(ports.PortConflict, "styled snapshot is truncated or for another pane or source")
	}
	return live.Snapshot{Text: r.Text, Format: r.Format}, nil
}

func (s pollScreens) SendText(ctx context.Context, pane, text string) error {
	return s.c.rt.HerdrPort.PaneSendText(ctx, s.cl.fence, s.cl.session, pane, text)
}

func (s pollScreens) SendKey(ctx context.Context, pane, key string) error {
	return s.c.rt.HerdrPort.PaneSendKeys(ctx, s.cl.fence, s.cl.session, pane, []string{key})
}

func pollPaneGone(ctx context.Context, c *core, run db.Run) bool {
	if run.PaneID == nil || strings.TrimSpace(*run.PaneID) == "" {
		return false
	}
	cl, ok := pollClientForRun(ctx, c, run)
	if !ok {
		return false
	}
	h := c.rt.HerdrPort
	pane, err := h.PaneGet(ctx, cl.fence, cl.session, *run.PaneID)
	if err != nil {
		return false
	}
	if pane == nil {
		return true
	}
	return pollPaneIDReused(ctx, h, cl, run)
}

func pollPaneIDReused(ctx context.Context, h ports.HerdrPort, cl pollClient, run db.Run) bool {
	pane := strings.TrimSpace(pollDeref(run.PaneID))
	if pane == "" {
		return false
	}
	other, err := h.AgentGet(ctx, cl.fence, cl.session, pane)
	if err != nil || other == nil || pollIsRunAgent(*other, run) {
		return false
	}
	ours := strings.TrimSpace(pollDeref(run.NativeSessionID))
	theirs := pollHerdrSessionID(*other)
	if ours == "" || theirs == "" || ours == theirs {
		return false
	}
	agents, err := h.AgentList(ctx, cl.fence, cl.session)
	if err != nil {
		return false
	}
	for _, a := range agents {
		if pollHerdrSessionID(a) == ours {
			return false
		}
	}
	return true
}

func pollIsRunAgent(a ports.HerdrAgentInfo, run db.Run) bool {
	terminal, name := strings.TrimSpace(pollDeref(run.TerminalID)), strings.TrimSpace(pollDeref(run.AgentName))
	if terminal == "" || name == "" {
		return false
	}
	return a.TerminalID != nil && strings.TrimSpace(*a.TerminalID) == terminal && strings.TrimSpace(a.Name) == name
}

func pollHerdrSessionID(a ports.HerdrAgentInfo) string {
	s := a.AgentSession
	if s == nil || (s.Kind != nil && *s.Kind != "id") {
		return ""
	}
	return strings.TrimSpace(s.Value)
}

type pollStuckHost struct {
	c *core
	w *lifecyclePollWiring
}

func (h pollStuckHost) EmitTurn(ctx context.Context, turn ports.TurnID) {
	h.w.messages.EmitTurn(ctx, turn)
}

func (h pollStuckHost) EmitMessageAdded(ctx context.Context, bot ports.BotID, m db.Message) {
	h.w.messages.EmitMessageAdded(ctx, bot, m)
}

func (h pollStuckHost) FlushQueuedLocked(ctx context.Context, guard ports.BotLockGuard) error {
	p := h.w.peers.get()
	if p.queue == nil {
		pollPeerMissing("queue")
		return errPollGap
	}
	return p.queue.FlushQueuedLocked(ctx, guard)
}

func (h pollStuckHost) LocalTranscriptAllowed(context.Context, db.Bot, string) bool {
	pollGap("stuckturns.Host.LocalTranscriptAllowed")
	return false
}

func (h pollStuckHost) CodexExactReply(context.Context, db.Bot, db.Run, []string) (string, bool) {
	pollGap("stuckturns.Host.CodexExactReply")
	return "", false
}

func (h pollStuckHost) CodexHome(context.Context, db.Bot) (string, bool) {
	pollGap("stuckturns.Host.CodexHome")
	return "", false
}

func (h pollStuckHost) TurnEchoTexts(ctx context.Context, turn ports.TurnID) ([]string, error) {
	return poller.TurnEchoTexts(ctx, h.c.store, turn)
}

func (h pollStuckHost) AgyHolds(context.Context, db.Run, ports.TurnID) (bool, error) {
	pollGap("stuckturns.Host.AgyHolds")
	return false, errPollGap
}

func (h pollStuckHost) BeforeIdleClose(context.Context, db.Run, db.Turn) (stuckturns.Recovery, error) {
	pollGap("stuckturns.Host.BeforeIdleClose")
	return stuckturns.Wait, errPollGap
}

type pollHousekeeping struct {
	c *core
	w *lifecyclePollWiring
}

func (h pollHousekeeping) SweepDeadPanes(ctx context.Context) {
	p := h.w.peers.get()
	if p.deadPanes == nil {
		pollPeerMissing("dead panes sweep")
		return
	}
	p.deadPanes(ctx)
}

func (h pollHousekeeping) RetainRuns(context.Context, []ports.RunID) {
	pollGap("stuckturns.Housekeeping.RetainRuns")
}

func (h pollHousekeeping) RevokeAllOrphanedQueuedTurns(ctx context.Context) {
	p := h.w.peers.get()
	if p.queue == nil {
		pollPeerMissing("queue")
		return
	}
	p.queue.RevokeAllOrphanedQueuedTurns(ctx)
}

func (h pollHousekeeping) SweepChildAlerts(ctx context.Context) {
	send := h.w.peers.get().alertSend
	if send == nil || h.c.rt.HostRuntime == nil {
		pollPeerMissing("child alert delivery")
		return
	}
	deps := lcaux.AlertDeps{Store: h.c.store, State: h.w.alerts, Clock: h.c.rt.Clock, Herdr: h.c.rt.HerdrPort, HostRun: h.c.rt.HostRuntime, Delivery: send}
	lcaux.SweepChildAlerts(ctx, deps, func(name string, fn func(context.Context)) { h.c.rt.BgTasks.Go(ctx, name, fn) }, lcaux.AlertRetry[:])
}

func (h pollHousekeeping) SweepChildDone(ctx context.Context) {
	p := h.w.peers.get()
	if p.childDone == nil {
		pollPeerMissing("relay child done")
		return
	}
	p.childDone.ChildDoneSweep(ctx)
}

type pollSpoolHosts struct {
	c *core
	w *lifecyclePollWiring
}

func (h pollSpoolHosts) Fence(ctx context.Context, host string) (ports.HostFence, bool) {
	if h.c.rt.HostRuntime == nil {
		pollPeerMissing("HostRuntime")
		return ports.HostFence{}, false
	}
	f, err := h.c.rt.HostRuntime.CurrentFence(ctx, host)
	if err != nil || f == nil {
		return ports.HostFence{}, false
	}
	return *f, true
}

func (h pollSpoolHosts) ConnectedRemotes(ctx context.Context) []string {
	p := h.w.peers.get()
	if p.hosts == nil {
		pollPeerMissing("hosts")
		return nil
	}
	return p.hosts.ConnectedRemotes(ctx)
}

type pollSpoolProcessor struct{ w *lifecyclePollWiring }

func (p pollSpoolProcessor) ProcessLocked(ctx context.Context, guard ports.BotLockGuard, body hookrecv.HookBody) error {
	peer := p.w.peers.get().processor
	if peer == nil {
		pollPeerMissing("hookproc processor")
		return errPollGap
	}
	return peer.ProcessLocked(ctx, guard, body)
}

func pollDeref(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}
