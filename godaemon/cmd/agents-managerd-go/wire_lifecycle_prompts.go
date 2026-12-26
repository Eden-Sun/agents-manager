package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"

	apicore "github.com/Eden-Sun/agents-manager/godaemon/internal/api/core"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/herdr"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/blockedreason"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/dangerousrm"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/limitmenu"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/messages"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/observed"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/observewire"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/rmconfirm"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/runwire"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/surveydismiss"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/tuiprompts"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/runners/codexmigration"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/runners/surveywatch"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/webpush"
)

type promptsWiring struct {
	reasons        *blockedreason.Tracker
	dangerous      *dangerousrm.Service
	dangerousWatch *dangerousrm.Watcher
	rmConfirm      *rmconfirm.Presser
	survey         *surveydismiss.Dismisser
	limitMenu      *limitmenu.Presser
	codexMigration *codexmigration.Tracker
	watcher        *surveywatch.Watcher
}

func wireLifecyclePrompts(c *core) error {
	io := liveIO{c}
	flush := func(bot string) { c.lcSend.send.Queue.ScheduleFlushQueued(bot) }
	var p promptsWiring
	var err error
	if p.rmConfirm, err = rmconfirm.New(rmconfirm.Deps{
		Store: c.store, Routes: surveyRoutes{c}, Enabled: c.rmAutoApprove, TryBotLock: c.tryBotLock,
		Announced: func(runID string) bool { return p.dangerous.IsOpen(runID) }, OnPhone: c.holds.OnPhone,
	}); err != nil {
		return err
	}
	if p.dangerous, err = dangerousrm.New(dangerousrm.Deps{
		Store: c.store, Messages: promptMessages{c}, Status: botStatusEmitter{c}, Flush: promptFlush(flush),
		Auto: func(runID string, rm tuiprompts.DangerousRm) bool { return p.rmConfirm.Handled(runID, rm.Command) },
	}); err != nil {
		return err
	}
	if p.dangerousWatch, err = dangerousrm.NewWatcher(c.lifetime(), p.dangerous, dangerousrm.WatchDeps{
		Panes: c.rt.RunPaneReader, Tasks: c.rt.BgTasks, Clock: c.rt.Clock,
		First: p.rmConfirm.Observe,
	}); err != nil {
		return err
	}
	if p.survey, err = surveydismiss.New(surveydismiss.Deps{
		Store: c.store, Routes: surveyRoutes{c}, FirstGiveUp: c.lcSend.send.Resume.FirstGiveUp,
	}); err != nil {
		return err
	}
	if p.limitMenu, err = c.newLimitMenu(); err != nil {
		return err
	}
	alerts := runChildAlerts{c}
	if p.codexMigration, err = codexmigration.New(c.lifetime(), codexmigration.Deps{
		Store: c.store, Panes: c.rt.RunPaneReader, Locks: c.rt.BotLock, Tasks: c.rt.BgTasks,
		Messages: promptMessages{c}, CwdPrompt: c.lcSend.send.Delivery.CwdPrompt,
		EmitBotStatus: io.emitStatus, BotStatusChanged: io.emitStatus,
		OnChildBlocked: alerts.OnChildBlocked, ChildAlertsForget: alerts.Forget, FlushQueued: flush,
	}); err != nil {
		return err
	}
	if p.reasons, err = blockedreason.New(blockedreason.Deps{
		BotKind: c.promptBotKind,
		ReadPane: func(ctx context.Context, run db.Run) (string, bool) {
			return io.ReadVisible(ctx, run, 80)
		},
		EmitBotStatus: io.emitStatus,
	}, blockedreason.Sources{
		CodexMigrationDialog: func(runID string) (blockedreason.Reason, bool) {
			d, ok := p.codexMigration.OpenDialog(runID)
			return blockedreason.Reason(d.Reason()), ok
		},
		DangerousRmOpen:     p.dangerous.IsOpen,
		AgyLabel:            c.lcObs.paused.AgyLabel,
		AgyToolConfirmation: c.agyBusyTracker().ToolConfirmationPending,
		SessionPausedForced: c.lcObs.paused.IsForced,
		CodexAsync:          c.pending.codexAsync,
	}); err != nil {
		return err
	}
	if p.watcher, err = surveywatch.New(c.surveyPorts(p, flush)); err != nil {
		return err
	}
	c.prompts = p

	in := &c.events.in
	in.DangerousRm, in.DangerousBlock = p.dangerous, p.dangerousWatch
	in.Survey, in.CodexMigration = p.survey, p.codexMigration
	in.BlockedReasons, in.CodexQuestions = p.reasons, c.pending.codexAsync
	in.FalseBlocked = promptFalseBlocked{c}

	c.lcObs.peers.mu.Lock()
	c.lcObs.peers.blocked = p.reasons
	c.lcObs.peers.mu.Unlock()
	c.lcRun.peers.BlockedReason = p.reasons.JSON
	c.lcRun.peers.ForgetBlockedReason = p.reasons.Forget
	c.lcRun.peers.SurveyLoop = p.watcher.Run
	c.lcSend.peers.DangerousRmNotify = func(ctx context.Context, run db.Run, rm tuiprompts.DangerousRm) {
		p.dangerous.NotifyOnce(ctx, run, rm)
	}
	for i := range c.loops {
		if c.loops[i].name == runwire.LoopSurvey {
			c.loops[i].restartable = true
		}
	}
	return wireTurboApply(c)
}

func (p promptsWiring) retainRuns(active []string) {
	p.survey.RetainRuns(active)
	p.limitMenu.RetainRuns(active)
	p.rmConfirm.RetainRuns(active)
	p.codexMigration.RetainRuns(active)
	p.reasons.RetainRuns(active)
}

type promptBlockedText struct {
	questions *apicore.Runtime
	reasons   *blockedreason.Tracker
}

func (c *core) blockedText() webpush.BlockedTextProvider {
	return promptBlockedText{
		questions: &apicore.Runtime{
			Store: c.store, PendingLocal: c.pending.local, PendingRemote: c.pending.remote,
			CodexAsync: c.pending.codexAsync, Jev: c.pending.jev,
		},
		reasons: c.prompts.reasons,
	}
}

func (t promptBlockedText) PendingQuestionText(ctx context.Context, botID string) string {
	return t.questions.PendingQuestionText(ctx, botID)
}

func (t promptBlockedText) BlockedReasonText(_ context.Context, runID string) string {
	r, _ := t.reasons.Of(runID)
	return r.Text
}

func (c *core) surveyPorts(p promptsWiring, flush func(string)) surveywatch.Ports {
	return surveywatch.Ports{
		ActiveRuns: func(ctx context.Context) (runs []db.Run, err error) {
			err = c.store.Read(func(q db.CoreConn) (err error) {
				runs, err = db.AllActiveRuns(ctx, q)
				return err
			})
			return runs, err
		},
		ObserveClaudeMenu: func(ctx context.Context, run *db.Run, active []string) (bool, error) {
			t, err := c.observedTracker()
			if err != nil {
				return false, err
			}
			t.RetainMenuReceipts(active)
			if run == nil {
				return false, nil
			}
			return t.ObserveMenu(ctx, *run)
		},
		ForgetPaused: func(ctx context.Context, runs []db.Run) {
			c.lcObs.paused.ForgetEnded(ctx, c.store, runs)
		},
		ForgetDangerousRm: p.dangerous.ForgetEnded,
		ReblockIfPrompt: func(ctx context.Context, run db.Run) (bool, error) {
			t, err := c.observedTracker()
			if err != nil {
				return false, err
			}
			return t.ReblockIfPrompt(ctx, run)
		},
		SettleStaleWorking: func(ctx context.Context, run db.Run) (bool, error) {
			t, err := c.observedTracker()
			if err != nil {
				return false, err
			}
			return t.SettleStaleWorking(ctx, run)
		},
		TryBotLock: func(bot string) (func(), bool) {
			g, ok := c.rt.BotLock.TryLockBot(bot)
			if !ok {
				return nil, false
			}
			return g.Unlock, true
		},
		AcceptResumeMenu:    c.lcSend.send.Resume.AcceptIfShown,
		BotStatusChanged:    liveIO{c}.emitStatus,
		ScheduleFlushQueued: flush,
		DangerousRmOpen:     p.dangerous.IsOpen,
		DismissSurvey:       p.survey.DismissSurveyIfShown,
		ObserveLimitMenu:    p.limitMenu.Observe,
		ObserveDangerousRm:  p.dangerousWatch.Observe,
		SessionPausedForced: c.lcObs.paused.IsForced,
		ObserveSessionPause: c.observeSessionPause,
		ObserveCodexMigrate: p.codexMigration.Observe,
		ObserveBlocked:      p.reasons.Observe,
		ObserveCodexAsk:     c.pending.codexAsync.Observe,
		SettleFalseBlocked:  promptFalseBlocked{c}.SettleFalseBlocked,
	}
}

type sessionPauseObserver interface {
	Observe(ctx context.Context, run db.Run)
}

var sessionPauseGap sync.Once

func (c *core) observeSessionPause(ctx context.Context, run db.Run) {
	if o, ok := c.events.in.SessionPause.(sessionPauseObserver); ok {
		o.Observe(ctx, run)
		return
	}
	sessionPauseGap.Do(func() {
		slog.Warn("接線缺口：問卷巡邏看不到 Session paused 選單，events.in.SessionPause 沒有提供 Observe")
	})
}

func (c *core) observedTracker() (*observed.Tracker, error) {
	rt, err := c.lcObs.hooks.runtime()
	if err != nil {
		return nil, err
	}
	return rt.tracker, nil
}

func (c *core) promptBotKind(ctx context.Context, id string) (string, bool) {
	var bot *db.Bot
	if err := c.store.Read(func(q db.CoreConn) (err error) {
		bot, err = db.Fetch[db.Bot](ctx, q, id)
		return err
	}); err != nil || bot == nil {
		return "", false
	}
	return bot.Kind, true
}

type promptFalseBlocked struct{ c *core }

func (f promptFalseBlocked) SettleFalseBlocked(ctx context.Context, run db.Run) (bool, error) {
	t, err := f.c.observedTracker()
	if err != nil {
		return false, err
	}
	return t.SettleFalseBlocked(ctx, run)
}

type promptFlush func(bot string)

func (f promptFlush) ScheduleFlushQueued(bot ports.BotID) { f(bot) }

type promptMessages struct{ c *core }

func (m promptMessages) Insert(ctx context.Context, n messages.NewMessage) (db.Message, error) {
	if get := m.c.lcRun.peers.Messages; get != nil {
		if svc := get(); svc != nil {
			return svc.Insert(ctx, n)
		}
	}
	slog.Warn("接線缺口：messages.Service 還沒接上，確認框的系統訊息沒有寫進對話", "conversation", n.ConversationID)
	return db.Message{}, runwire.ErrNotWired
}

type surveyRoutes struct{ c *core }

func (r surveyRoutes) SessionForRun(ctx context.Context, run db.Run) (string, bool) {
	client, err := r.c.pendingClients().For(ctx, run)
	if err != nil {
		if !errors.Is(err, observewire.ErrHandedOff) {
			slog.Debug("survey: no herdr session for run", "run", run.ID, "error", err)
		}
		return "", false
	}
	return client.Session(), true
}

func (r surveyRoutes) ClientForSession(ctx context.Context, host, session string) (surveydismiss.Client, bool) {
	fence, err := r.c.hosts.auth.Fence(ctx, host)
	if err != nil || fence == nil || r.c.rt.HerdrPort == nil || !r.c.hosts.sessions.SessionRoutable(host, session) {
		return nil, false
	}
	return surveyClient{herdr: r.c.rt.HerdrPort, fence: *fence, session: session}, true
}

type surveyClient struct {
	herdr   ports.HerdrPort
	fence   ports.HostFence
	session ports.SessionID
}

func (s surveyClient) PaneRead(ctx context.Context, pane, source string, lines uint32) (herdr.PaneRead, error) {
	r, err := s.herdr.PaneRead(ctx, s.fence, s.session, pane, ports.PaneReadSource(source), lines)
	if err != nil {
		return herdr.PaneRead{}, err
	}
	return herdr.PaneRead{PaneID: r.PaneID, Source: r.Source, Format: r.Format, Text: r.Text, Revision: r.Revision, Truncated: r.Truncated}, nil
}

func (s surveyClient) PaneSendKeys(ctx context.Context, pane string, keys []string) error {
	return s.herdr.PaneSendKeys(ctx, s.fence, s.session, pane, keys)
}

func (s surveyClient) SocketPath() string {
	return fmt.Sprintf("%s#%d", s.fence.HostID, s.fence.Generation)
}
