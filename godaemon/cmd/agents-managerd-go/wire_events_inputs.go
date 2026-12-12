package main

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/hosts"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/blockedreason"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/composerdraft"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/messages"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/runners/events"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/runners/reconcile"
)

const (
	codexNoticeDelay       = 500 * time.Millisecond
	idleTranscriptDelay    = 2 * time.Second
	sessionPauseReadLines  = 80
	gapEventAgyDialog      = "sendwire.Ext.AgyDialog"
	gapEventPaneIdentities = "paneidentity.Probes.RetainBots"
)

var eventInputGaps = map[string]string{
	gapEventAgyDialog:      "life：agy_screen::blocking_dialog 尚無 Go 實作，c.lcSend.peers.AgyDialog 是 nil；未接前 agy 的對話框不補標 blocked、也不判斷輸入框有沒有卡住的草稿",
	gapEventPaneIdentities: "misc（runners/reconcile）：wireRunnersHostPass 建的 paneidentity.Probes 沒有存進 c.run.reconcile，刪掉的 bot 的探測紀錄清不到",
}

var eventGapWarned sync.Map

func eventGap(name string) {
	if _, loaded := eventGapWarned.LoadOrStore(name, true); !loaded {
		slog.Warn("接線缺口：events", "method", name, "reason", eventInputGaps[name])
	}
}

func (c *core) bindEventInputs() error {
	in := &c.events.in
	composer, err := events.NewComposerWatch(events.ComposerWatchDeps{
		Store: c.store, Clock: c.rt.Clock, Tasks: c.rt.BgTasks, Lifetime: c.lifetime(),
		Present: c.composerDraftPresent, Emit: c.runnerEmit,
	})
	if err != nil {
		return err
	}
	pause, err := events.NewSessionPause(events.SessionPauseDeps{
		Store: c.store, Clock: c.rt.Clock, Tasks: c.rt.BgTasks, Lifetime: c.lifetime(), Marks: c.lcObs.paused,
		Read: func(ctx context.Context, run db.Run) (string, bool) {
			return liveIO{c}.ReadVisible(ctx, run, sessionPauseReadLines)
		},
		AgyDialog: c.agyDialogLabel, EmitBot: botStatusEmitter{c}.EmitBotStatus, Flush: in.Queue.FlushQueued, Composer: composer,
		CloseTurn: func(ctx context.Context, run ports.RunID, turn ports.TurnID) (ports.TurnID, bool) {
			return c.lcPoll.stuck.CloseAfterSessionPaused(ctx, run, turn)
		},
	})
	if err != nil {
		return err
	}
	notices := eventNotices{c}
	in.Observers = eventObservers{c}
	in.Stall = eventStalls{c}
	in.CodexNotice = notices
	in.SessionPause = pause
	in.Composer = composer
	in.Transcript = eventTranscripts{c}
	if c.lcRun.peers.ScheduleCodexNoticeCapture == nil {
		c.lcRun.peers.ScheduleCodexNoticeCapture = notices.ScheduleCodexNoticeCapture
	}
	c.bindReconcileInputs()
	c.bindHostInputs()
	in.RetainBotState = c.retainEventBots
	c.events.status = statusInputs{
		Counts: c.bgCounts, Overlay: c.lcRun.run.Overlay, CacheClock: c.lcTurn.ledger, Flags: apiSendNowFlags{c}, LimitHits: c.lcErr.hits,
	}
	return nil
}

func (c *core) bindReconcileInputs() {
	in, runner := &c.events.in, c.run.reconcile.runner
	in.Reconcile = runner
	in.RequestImmediatePass = runner.RequestImmediatePass
	in.ReconcileAndAutostart = func(ctx context.Context, host string, autostart bool) {
		messages.ReconcileAndAutostart(ctx, eventReconciler{runner}, host, autostart)
	}
	c.events.recovery.Authority = c.hosts.authority
	c.events.recovery.PassLock = runner
	c.events.recovery.Restarter = upgradeBots{c}
}

func (c *core) bindHostInputs() {
	in := &c.events.in
	in.Hosts = c.titleHosts
	in.HostFence = func(ctx context.Context, host string) (ports.HostFence, bool) {
		fence, err := c.hosts.auth.Fence(ctx, host)
		if err != nil || fence == nil {
			return ports.HostFence{}, false
		}
		return *fence, true
	}
	in.PollTitles = func(ctx context.Context, host, session, fallback string) {
		if fence, ok := in.HostFence(ctx, host); ok {
			c.lcPoll.messages.PollTitles(ctx, c.rt.HerdrPort, fence, session, fallback)
		}
	}
	in.DefaultIsUp = func() bool { return c.lcRun.run.DefaultConnected.Get() }
	in.ClaudeIdentities = func(ctx context.Context, host string) []string {
		var out []string
		for _, id := range c.run.probes.identities(ctx, host) {
			if id.Kind == "claude" {
				out = append(out, id.Name)
			}
		}
		return out
	}
	in.IdentityConfigDir = func(ctx context.Context, host, identity string) (string, error) {
		if identity == "" {
			return c.lcRun.start.IdentityConfigDir(ctx, host, nil)
		}
		return c.lcRun.start.IdentityConfigDir(ctx, host, &identity)
	}
	in.HostTools = c.hosts.tools.Snapshot
	in.KindDisabled = c.run.kindPrefs.KindDisabled
	in.HerdrServerVersion = c.herdrServerVersion
	in.AutoUpdateKinds = (&autoUpdateKinds{c: c}).read
}

type eventObservers struct{ c *core }

func (o eventObservers) ObserveAgentStatus(run, status string) {
	o.c.lcPoll.stuck.Timers().Observe(run, status, o.c.rt.Clock.MonoNow())
}

func (o eventObservers) ObserveIdleStatus(run, status string) { o.c.sup.w.ObserveStatus(run, status) }

type eventStalls struct{ c *core }

func (s eventStalls) CancelStall(_ context.Context, run string) { s.c.state.StallTimers.Cancel(run) }

type eventNotices struct{ c *core }

func (n eventNotices) ScheduleCodexNoticeCapture(bot, run string) {
	c := n.c
	c.rt.BgTasks.Go(c.lifetime(), "codex notice capture", func(ctx context.Context) {
		if c.rt.Clock.Sleep(ctx, codexNoticeDelay) != nil {
			return
		}
		guard, err := c.rt.BotLock.LockBot(ctx, bot)
		if err != nil {
			slog.Debug("codex notice capture skipped: bot lock", "bot", bot, "run", run, "error", err)
			return
		}
		defer guard.Unlock()
		if err := (pollEffects{c}).CaptureUsageNotices(ctx, bot, run); err != nil {
			slog.Debug("codex notice capture failed", "bot", bot, "run", run, "error", err)
		}
	})
}

type eventTranscripts struct{ c *core }

func (t eventTranscripts) Spawn(run, bot string) {
	c := t.c
	c.rt.BgTasks.Go(c.lifetime(), "idle transcript sync", func(ctx context.Context) {
		if c.rt.Clock.Sleep(ctx, idleTranscriptDelay) != nil {
			return
		}
		guard, err := c.rt.BotLock.LockBot(ctx, bot)
		if err != nil {
			slog.Warn("idle transcript sync failed", "run", run, "error", err)
			return
		}
		defer guard.Unlock()
		if err := t.sync(ctx, run); err != nil {
			slog.Warn("idle transcript sync failed", "run", run, "error", err)
		}
	})
}

func (t eventTranscripts) sync(ctx context.Context, run string) error {
	inFlight, err := events.Store{S: t.c.store}.InFlightTurn(ctx, run)
	if err != nil || inFlight {
		return err
	}
	rt, err := t.c.lcObs.hooks.runtime()
	if err != nil {
		return err
	}
	_, err = rt.transcript.Sync(ctx, run)
	return err
}

type eventReconciler struct{ *reconcile.Runner }

func (r eventReconciler) AutostartAfterReconcile(ctx context.Context, host ports.HostID) {
	r.Runner.AutostartAfterReconcile(ctx, host, true)
}

func (c *core) agyDialogLabel(run db.Run, screen string) (label *string, open, readable bool) {
	dialog := c.lcSend.peers.AgyDialog
	if dialog == nil {
		eventGap(gapEventAgyDialog)
		return nil, false, false
	}
	if _, text, ok := dialog(screen); ok {
		return &text, true, true
	}
	if c.lcPoll.agyBusy.ToolConfirmationPending(run.ID) {
		text := blockedreason.AgyPermissionText
		return &text, true, true
	}
	return nil, false, true
}

func (c *core) composerDraftPresent(ctx context.Context, run db.Run) (present, readable bool) {
	var bot *db.Bot
	if err := c.store.Read(func(q db.CoreConn) (err error) {
		bot, err = db.Fetch[db.Bot](ctx, q, run.BotID)
		return err
	}); err != nil || bot == nil || len(composerdraft.Actions(bot.Kind)) == 0 {
		return false, false
	}
	if bot.Kind == "agy" && c.lcSend.peers.AgyDialog == nil {
		eventGap(gapEventAgyDialog)
		return false, false
	}
	pane, ok := c.apiPaneForRun(ctx, run)
	if !ok {
		return false, false
	}
	snap, err := c.lcSend.send.Draft.Snapshot(ctx, apiDraftPane{pane}, run, *bot)
	if err != nil {
		return false, false
	}
	if snap["state"] != "draft" {
		return false, true
	}
	_, has := snap["draft_token"].(string)
	return has, true
}

func (c *core) titleHosts(context.Context) []events.TitleHost {
	links, err := c.hosts.sessions.Links()
	if err != nil {
		slog.Warn("host links unreadable; no host this round", "error", err)
		return nil
	}
	out := make([]events.TitleHost, len(links))
	for i, l := range links {
		out[i] = events.TitleHost{Name: l.Name, Local: l.Name == hosts.LocalHost, Connected: l.Connected}
	}
	return out
}

func (c *core) herdrServerVersion(_ context.Context, host string) (string, bool) {
	if st, ok := c.hosts.link.StatusOf(host); !ok || !st.Connected {
		return "", false
	}
	client := c.hosts.conns.mgr.Client(host)
	if client == nil {
		return "", false
	}
	pong, ok := client.LastPong()
	return pong.Version, ok
}

type autoUpdateKinds struct {
	c    *core
	mu   sync.Mutex
	seen bool
	last []string
}

func (a *autoUpdateKinds) read(ctx context.Context) []string {
	a.mu.Lock()
	defer a.mu.Unlock()
	raw, err := a.c.rt.LocalFS.ReadFile(ctx, a.c.hosts.cfg.Path(), 0)
	if err == nil && strings.TrimSpace(string(raw)) == "" {
		err = errors.New("config.toml is blank")
	}
	var cfg config.Config
	if err == nil {
		cfg, err = config.Parse(raw)
	}
	if err != nil {
		slog.Warn("[updates] could not be re-read; keeping the last value", "error", err)
		if a.seen {
			return a.last
		}
		if cfg, err = a.c.hosts.cfg.Get(); err != nil {
			return nil
		}
		return cfg.Updates.Auto
	}
	a.seen, a.last = true, cfg.Updates.Auto
	return a.last
}

func (c *core) retainEventBots(_ context.Context, live []string) {
	eventGap(gapEventPaneIdentities)
	c.lcRun.stop.RetainBots(live)
	c.lcSend.send.RetainBots(live)
	c.lcErr.nudges.RetainBots(live)
	c.lcRun.alerts.RetainBots(live)
	c.state.BotLocks.Retain(live)
}
