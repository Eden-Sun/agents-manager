package stop

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/intents"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/kinds"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/runstate"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

type options struct {
	forRestart                bool
	onlyIfIdle                bool
	jobs                      ports.JobsRule
	fence                     *ports.HostFence
	promoteRun, promoteIntent string
}

func (s *Service) StopBot(ctx context.Context, bot ports.BotID) (bool, error) {
	guard, err := s.d.Locks.LockBot(ctx, bot)
	if err != nil {
		return false, up(err)
	}
	defer guard.Unlock()
	return s.StopBotLocked(ctx, guard)
}

func InDefaultSession(run db.Run) bool { return str(run.HerdrSession) == "default" }

func (s *Service) StopBotLocked(ctx context.Context, guard ports.BotLockGuard) (bool, error) {
	return s.stopLocked(ctx, guard, options{})
}

func (s *Service) StopForPromoteLocked(ctx context.Context, guard ports.BotLockGuard, runID, intentID string) (bool, error) {
	if runID == "" || intentID == "" {
		return false, intents.ErrPromoteSuperseded
	}
	return s.stopLocked(ctx, guard, options{promoteRun: runID, promoteIntent: intentID})
}

func (s *Service) StopBotLockedIfIdle(ctx context.Context, guard ports.BotLockGuard) (bool, error) {
	return s.stopLocked(ctx, guard, options{onlyIfIdle: true})
}

func (s *Service) StopForRestartLocked(ctx context.Context, guard ports.BotLockGuard, fence *ports.HostFence) (bool, error) {
	return s.stopLocked(ctx, guard, options{forRestart: true, fence: fence})
}

func (s *Service) StopForRestartIfIdleLocked(ctx context.Context, guard ports.BotLockGuard, jobs ports.JobsRule, fence *ports.HostFence) (bool, error) {
	return s.stopLocked(ctx, guard, options{forRestart: true, onlyIfIdle: true, jobs: jobs, fence: fence})
}

func (s *Service) stopLocked(ctx context.Context, guard ports.BotLockGuard, o options) (bool, error) {
	if !guard.Held() {
		return false, upstream("bot lock is not held")
	}
	ctx = context.WithoutCancel(ctx)
	botID := guard.BotID()
	bot, err := fetch[db.Bot](ctx, s, botID)
	if err != nil {
		return false, up(err)
	}
	if bot == nil {
		return false, notFound("bot")
	}
	if err := s.d.Runtime.RefuseHandedOff(ctx, botID); err != nil {
		return false, err
	}
	if kinds.IsAPI(bot.Kind) {
		return s.stopAPIBot(ctx, *bot, o)
	}
	if o.onlyIfIdle && !o.forRestart && s.d.OnPhone != nil && s.d.OnPhone(botID) {
		return false, conflict("not_idle", map[string]any{"bot_id": botID, "busy": "phone_mode"})
	}
	run, err := s.activeRun(ctx, botID)
	if err != nil {
		return false, up(err)
	}
	if o.promoteIntent != "" && (run == nil || run.ID != o.promoteRun) {
		return false, conflict("promote_source_run_changed", nil)
	}
	if run == nil {
		if o.fence != nil {
			s.race("restart_before_no_run_preview_cleanup", botID)
			if !s.d.Runtime.StopPreview(ctx, botID, o.fence) {
				slog.Warn("skipped preview cleanup because the scoped host authority changed", "bot", bot.Name, "host", o.fence.HostID)
				return false, conflict("host_superseded", map[string]any{"bot_id": botID, "host": o.fence.HostID})
			}
		} else {
			s.d.Runtime.StopPreview(ctx, botID, nil)
		}
		return false, nil
	}
	host, err := s.botHost(ctx, botID)
	if err != nil {
		return false, up(err)
	}
	s.race("restart_before_stop_client_lookup", botID)
	var c client
	if o.fence != nil {
		c, err = s.clientWithFence(ctx, *run, *o.fence)
	} else {
		c, err = s.clientForRun(ctx, *run)
	}
	if err != nil {
		return false, err
	}
	target, err := c.executionTarget(ctx, *run)
	if err != nil {
		return false, err
	}
	s.race("stop_before_stopping", botID)

	agySleep := o.onlyIfIdle && !o.forRestart && bot.Kind == "agy"
	if o.onlyIfIdle && (o.jobs.Refuse || agySleep) {
		read := s.d.Runtime.RefreshBackgroundJobs(ctx, *run, bot.Kind)
		if agySleep && !read {
			return false, conflict("not_idle", map[string]any{"bot_id": botID, "busy": "background_jobs_unreadable"})
		}
		if err := s.refuseBackgroundJobs(o.jobs, read, botID, run.ID); err != nil {
			return false, err
		}
	}

	var moved runstate.Moved
	var withdrawn []Withdrawn
	var freshProtection bool
	if o.onlyIfIdle {
		err = s.d.Store.Write(ctx, func(q db.CoreConn) (err error) {
			moved, err = AdmitIdleStop(ctx, q, run.ID, botID, o.forRestart, nil)
			return err
		})
	} else {
		moved, withdrawn, freshProtection, err = s.beginStop(ctx, run.ID, botID, !o.forRestart && !s.d.Runtime.RestartInProgress(botID), o.promoteIntent)
	}
	if err != nil {
		return false, up(err)
	}
	if done, ok, err := s.afterBegin(ctx, botID, run.ID, o.onlyIfIdle, moved, withdrawn); !ok {
		return done, err
	}
	dispatched, err := s.signalStop(ctx, *bot, *run, c, target, o.fence)
	if err != nil && !dispatched {
		if freshProtection {
			if releaseErr := s.d.Store.Write(ctx, func(q db.CoreConn) error {
				return intents.ReleaseUnsentPromoteStopOn(ctx, q, string(botID), run.ID, o.promoteIntent)
			}); releaseErr != nil {
				slog.Warn("could not release unsent promote stop protection; keeping the child", "bot", botID, "error", releaseErr)
			}
		}
		return false, err
	}
	if err != nil {
		slog.Warn("stop keys could not be sent; confirming the exit anyway", "bot", botID, "run", run.ID, "error", err)
	}
	outcome := s.confirmStopped(ctx, *bot, *run, c, target)
	if outcome == stillAlive || outcome == unknown {
		if outcome == stillAlive {
			s.BackToRunning(ctx, run.ID)
		} else {
			s.settle.Schedule(run.ID, runstate.Settle{Kind: runstate.SettleReconcile, Stuck: "stopping"})
		}
		s.notify(ctx, botID)
		return false, upstream(fmt.Sprintf("stop_not_confirmed: agent `%s` did not exit (%s); the run is not recorded as stopped", target, outcome))
	}
	s.race("stop_before_stopped", botID)
	return s.recordStopped(ctx, *bot, *run, host, o.forRestart)
}

func (s *Service) refuseBackgroundJobs(jobs ports.JobsRule, read bool, bot ports.BotID, run ports.RunID) error {
	jobs.Refuse = true
	n, known := s.d.Runtime.BackgroundJobsCount(run)
	switch busy := jobs.Busy(read, n, known); busy {
	case "":
		return nil
	case "background_jobs":
		return conflict("not_idle", map[string]any{"bot_id": bot, "busy": busy, "background_jobs": n})
	default:
		return conflict("not_idle", map[string]any{"bot_id": bot, "busy": busy})
	}
}

func (s *Service) afterBegin(ctx context.Context, bot ports.BotID, run ports.RunID, onlyIfIdle bool, moved runstate.Moved, withdrawn []Withdrawn) (bool, bool, error) {
	for _, w := range withdrawn {
		s.d.Queue.AnnounceRevoked(ctx, w.TurnID, w.Revoked)
	}
	s.notify(ctx, bot)
	if moved == runstate.Applied {
		return false, true, nil
	}
	if onlyIfIdle {
		return false, false, conflict("no_longer_idle", map[string]any{"bot_id": bot, "run_id": run})
	}
	slog.Info("stop: another path ended the run first; nothing left to stop", "bot", bot, "run", run)
	return false, false, nil
}

func (s *Service) beginStop(ctx context.Context, run ports.RunID, bot ports.BotID, withdraw bool, promoteIntent string) (moved runstate.Moved, withdrawn []Withdrawn, freshProtection bool, err error) {
	err = s.d.Store.Write(ctx, func(q db.CoreConn) (err error) {
		moved, err = runstate.Transition(ctx, q, run, runstate.Live, "stopping", nil)
		if err != nil || moved == runstate.Lost {
			return err
		}
		if promoteIntent != "" {
			freshProtection, err = intents.ProtectPromoteStopOn(ctx, q, string(bot), string(run), promoteIntent)
			if err != nil {
				return err
			}
		}
		if !withdraw {
			return nil
		}
		withdrawn, err = s.d.Queue.WithdrawWaitingTx(ctx, q, bot)
		return err
	})
	if err != nil {
		return runstate.Lost, nil, false, err
	}
	return moved, withdrawn, freshProtection, nil
}

func (s *Service) signalStop(ctx context.Context, bot db.Bot, run db.Run, c client, target string, fence *ports.HostFence) (dispatched bool, err error) {
	entered := false
	var keysErr error
	signal := func(ctx context.Context) error {
		entered = true
		if err := s.FailInFlight(ctx, run.ID, db.StopTurnReason); err != nil {
			return s.TurnUnwritable(ctx, bot.ID, run.ID, "停", err)
		}
		dispatched = true
		for range 2 {
			if err := c.sendKeys(ctx, target, "ctrl+c"); err != nil && keysErr == nil {
				keysErr = err
			}
			_ = s.d.Clock.Sleep(ctx, 500*time.Millisecond)
		}
		return nil
	}
	if fence != nil {
		ran, err := s.d.Hosts.RunIfCurrent(ctx, *fence, signal)
		if err != nil {
			if !entered {
				s.BackToRunning(ctx, run.ID)
				s.notify(ctx, bot.ID)
			}
			return dispatched, err
		}
		if !ran {
			s.BackToRunning(ctx, run.ID)
			s.notify(ctx, bot.ID)
			return dispatched, conflict("host_superseded", map[string]any{"bot_id": bot.ID, "host": fence.HostID})
		}
	} else if err := signal(ctx); err != nil {
		return dispatched, err
	}
	if !s.d.Runtime.StopPreview(ctx, bot.ID, fence) && fence != nil {
		slog.Info("skipped preview cleanup after the scoped host authority was superseded", "bot", bot.Name, "host", fence.HostID)
	}
	return dispatched, keysErr
}

type outcome string

const (
	gone         outcome = "Gone"
	forcedClosed outcome = "ForcedClosed"
	stillAlive   outcome = "StillAlive"
	unknown      outcome = "Unknown"
)

func (s *Service) confirmStopped(ctx context.Context, bot db.Bot, run db.Run, c client, target string) outcome {
	exited := false
	for range 20 {
		agent, agentErr := c.agentGet(ctx, target)
		if run.PaneID != nil {
			p, err := c.paneGet(ctx, *run.PaneID)
			if err == nil && (p == nil || (p.Agent == nil && agentErr == nil && agent == nil)) {
				exited = true
				break
			}
		}
		_ = s.d.Clock.Sleep(ctx, 500*time.Millisecond)
	}
	switch {
	case InDefaultSession(run):
		if exited {
			return gone
		}
		slog.Warn("agent did not exit within 10s; its pane is the user's own and is left open", "bot", bot.Name)
		return stillAlive
	case run.PaneID != nil:
		if !exited {
			current, currentErr := c.agentGet(ctx, *run.PaneID)
			if currentErr != nil || (current != nil && ports.JudgePaneOwnership(runIdentity(run), current.PaneIdentity()) != ports.PaneOwnershipOwn) {
				return unknown
			}
		}
		c.closePaneAndTab(ctx, run, *run.PaneID)
		if exited {
			return gone
		}
		slog.Warn("agent did not exit within 10s; closing its pane forcibly", "bot", bot.Name)
		p, err := c.paneGet(ctx, *run.PaneID)
		switch {
		case err != nil:
			return unknown
		case p == nil:
			return forcedClosed
		}
		return stillAlive
	case exited:
		return gone
	}
	return unknown
}

func (s *Service) recordStopped(ctx context.Context, bot db.Bot, run db.Run, host string, forRestart bool) (bool, error) {
	committed, err := s.commitStopped(ctx, run.ID, forRestart)
	if err != nil {
		slog.Warn("the agent is stopped but its run could not be recorded as stopped", "bot", bot.Name, "run", run.ID, "error", err)
		how := runstate.Settle{Kind: runstate.SettleFinishStop}
		if forRestart {
			how = runstate.Settle{Kind: runstate.SettleReconcile, Stuck: "stopping"}
		}
		s.settle.Schedule(run.ID, how)
		s.notify(ctx, bot.ID)
		return false, ports.NewLcUncommitted("stop_state_uncommitted", run.ID, "agent 已經停了，但 run 的狀態寫不進 DB；已排重試，會補記成停止", err.Error())
	}
	if committed == stopApplied {
		s.afterStop(ctx, bot.ID, run, host)
	}
	s.notify(ctx, bot.ID)
	return true, nil
}

type stopCommit int

const (
	stopApplied stopCommit = iota
	stopRelabelled
	stopLost
)

func (s *Service) commitStopped(ctx context.Context, run ports.RunID, forRestart bool) (stopCommit, error) {
	moved, err := s.transition(ctx, run, []string{"stopping"}, "stopped")
	switch {
	case err != nil:
		return stopLost, err
	case moved == runstate.Applied:
		return stopApplied, nil
	case forRestart:
		return stopLost, nil
	}
	err = s.d.Store.Write(ctx, func(q db.CoreConn) (err error) {
		moved, err = runstate.Relabel(ctx, q, run, "exited", "stopped")
		return err
	})
	if err != nil || moved == runstate.Lost {
		return stopLost, err
	}
	return stopRelabelled, nil
}

func (s *Service) afterStop(ctx context.Context, bot ports.BotID, run db.Run, host string) {
	s.d.Queue.RevokeOrphanedQueuedTurns(ctx, bot, "bot 已被停止")
	if run.PaneID == nil {
		return
	}
	session, err := s.d.Hosts.SessionForRun(ctx, run.ID)
	if err != nil || session == nil {
		return
	}
	s.d.Watches.Unwatch(paneKey(host, *session, *run.PaneID))
}

func (s *Service) TurnUnwritable(ctx context.Context, bot ports.BotID, run ports.RunID, what string, cause error) error {
	slog.Warn("the in-flight turn could not be closed; not touching the agent", "bot", bot, "run", run, "error", cause)
	s.BackToRunning(ctx, run)
	s.notify(ctx, bot)
	turn, err := s.inFlight(ctx, run)
	if err != nil {
		turn = nil
	}
	return &ports.LcError{Kind: ports.LcUnavailable, Body: map[string]any{
		"error": "turn_state_unwritable", "run_id": run, "turn_id": turnID(turn), "retryable": true, "retry_after_secs": 5,
		"message": "在飛的那一回合寫不進 DB，沒有" + what + "：agent 照常在跑（那一回合也還在跑），稍後再試。",
		"detail":  cause.Error(),
	}}
}

func (s *Service) BackToRunning(ctx context.Context, run ports.RunID) {
	if _, err := s.transition(ctx, run, []string{"stopping"}, "running"); err != nil {
		slog.Warn("could not put a run that did not stop back to running", "run", run, "error", err)
		s.settle.Schedule(run, runstate.Settle{Kind: runstate.SettleBackToRunning})
	}
}

func (s *Service) FinishStop(ctx context.Context, runID ports.RunID) {
	run, err := fetch[db.Run](ctx, s, runID)
	if err != nil || run == nil {
		return
	}
	guard, err := s.d.Locks.LockBot(ctx, run.BotID)
	if err != nil {
		return
	}
	defer guard.Unlock()
	if ctx.Err() != nil {
		return
	}
	ctx = context.WithoutCancel(ctx)
	host, err := s.botHost(ctx, run.BotID)
	if err != nil {
		slog.Warn("cannot read the host of a run whose stop is being recorded; retrying", "run", runID, "error", err)
		return
	}
	committed, err := s.commitStopped(ctx, runID, false)
	switch {
	case err != nil:
		slog.Warn("retrying the stopped record failed", "run", runID, "error", err)
	case committed == stopApplied:
		s.afterStop(ctx, run.BotID, *run, host)
	}
	s.notify(ctx, run.BotID)
}

func (s *Service) MovePaneToOwnTab(ctx context.Context, botID ports.BotID) error {
	guard, err := s.d.Locks.LockBot(ctx, botID)
	if err != nil {
		return up(err)
	}
	defer guard.Unlock()
	ctx = context.WithoutCancel(ctx)
	bot, run, err := s.botAndRun(ctx, botID)
	if err != nil {
		return err
	}
	if trimmed(run.PaneID) == "" {
		return notFound("pane")
	}
	pane := *run.PaneID
	c, err := s.clientForRun(ctx, *run)
	if err != nil {
		return err
	}
	info, err := c.paneGet(ctx, pane)
	if err != nil {
		return up(err)
	}
	if info == nil {
		s.triggerReconcile(botID)
		return notFound("pane")
	}
	if err := c.checkMoveTarget(ctx, *run, info); err != nil {
		if isPaneReused(err) {
			s.triggerReconcile(botID)
		}
		return err
	}
	if !s.current(ctx, c.fence) {
		return conflict("host_superseded", map[string]any{"bot_id": botID, "host": c.fence.HostID})
	}
	tabs, err := c.h.TabList(ctx, c.fence, c.session, info.WorkspaceID)
	if err != nil {
		return up(err)
	}
	solo := false
	for _, t := range tabs {
		if t.ID == info.TabID {
			solo = t.PaneCount <= 1
			break
		}
	}
	tab := info.TabID
	if !solo {
		var newTab, previous string
		ran, err := s.d.Hosts.RunIfCurrent(ctx, c.fence, func(ctx context.Context) error {
			var err error
			newTab, previous, err = c.h.PaneMoveToNewTab(ctx, c.fence, c.session, pane, tabLabel(*bot))
			return err
		})
		if err != nil {
			return up(err)
		}
		if !ran {
			return conflict("host_superseded", map[string]any{"bot_id": botID, "host": c.fence.HostID})
		}
		if previous != "" && previous != newTab {
			c.closeTabIfEmpty(ctx, info.WorkspaceID, previous)
		}
		tab = newTab
	}
	err = s.d.Store.Write(ctx, func(q db.CoreConn) error {
		_, err := q.ExecContext(ctx, "UPDATE runs SET workspace_id = ?, tab_id = ? WHERE id = ?", info.WorkspaceID, tab, run.ID)
		return err
	})
	if err != nil {
		return up(err)
	}
	s.notify(ctx, botID)
	return nil
}

func (s *Service) botAndRun(ctx context.Context, botID ports.BotID) (*db.Bot, *db.Run, error) {
	bot, err := fetch[db.Bot](ctx, s, botID)
	if err != nil {
		return nil, nil, up(err)
	}
	if bot == nil {
		return nil, nil, notFound("bot")
	}
	run, err := s.activeRun(ctx, botID)
	if err != nil {
		return nil, nil, up(err)
	}
	if run == nil {
		return nil, nil, notFound("run")
	}
	return bot, run, nil
}

func isPaneReused(err error) bool {
	var lc *ports.LcError
	return errors.As(err, &lc) && lc.Kind == ports.LcConflict && lc.Body["reason"] == "pane_reused"
}

func (s *Service) triggerReconcile(botID ports.BotID) {
	host, err := s.botHost(context.Background(), botID)
	if err != nil || host == "" {
		return
	}
	s.d.Tasks.Go(context.Background(), "reconcile-pane-reused", func(ctx context.Context) {
		if err := s.d.Runtime.ReconcileHost(ctx, host); err != nil && ctx.Err() == nil {
			slog.Warn("reconcile after pane mismatch failed", "bot", botID, "host", host, "error", err)
		}
	})
}
