package start

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/kinds"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/lcaux"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/runstate"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/muse"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

const RestartIntentTTLSecs int64 = 15 * 60

func (s *Service) busyReasonLocked(ctx context.Context, botID ports.BotID, refuseBackgroundJobs bool) (*string, error) {
	run, err := activeRun(ctx, s, botID)
	if err != nil {
		return nil, up(err)
	}
	why := ""
	switch {
	case run == nil:
		why = "not_running"
	case run.State != "running":
		why = "not_running"
	case run.AgentStatus == "working":
		why = "working"
	case run.AgentStatus == "blocked":
		why = "blocked"
	case run.AgentStatus != "idle":
		why = "unknown_status"
	default:
		var turn *db.Turn
		if err := s.read(func(q db.CoreConn) (err error) {
			turn, err = db.InFlightTurn(ctx, q, run.ID)
			return err
		}); err != nil {
			return nil, up(err)
		}
		if turn != nil {
			why = "turn_in_flight"
		}
	}
	if why != "" {
		return &why, nil
	}
	if refuseBackgroundJobs {
		bot, err := fetchBot(ctx, s, botID)
		if err != nil {
			return nil, up(err)
		}
		if bot != nil {
			s.d.Jobs.Refresh(ctx, *run, bot.Kind)
			if n, ok := s.d.Jobs.Known(run.ID); ok && n > 0 {
				why = fmt.Sprintf("background_jobs:%d", n)
				return &why, nil
			}
		}
	}
	return nil, nil
}

func (s *Service) SetComposerCheck(check func(ctx context.Context, run db.Run, bot db.Bot) string) {
	s.composerCheck = check
}

func (s *Service) SetLoginRefused(fn func(ctx context.Context, bot db.Bot, run *db.Run)) {
	s.loginRefused = fn
}

func (s *Service) composerHeldLocked(ctx context.Context, bot db.Bot) (string, error) {
	run, err := activeRun(ctx, s, bot.ID)
	if err != nil {
		return "", up(err)
	}
	if run == nil {
		return "not_running", nil
	}
	if s.composerCheck == nil {
		return "composer_unchecked", nil
	}
	return s.composerCheck(ctx, *run, bot), nil
}

func (s *Service) RestartBotWith(ctx context.Context, botID ports.BotID, opts ports.StartOpts) (ports.RunID, error) {
	return s.restartWithAuthority(ctx, botID, opts, nil)
}

func (s *Service) RestartBotWithHostFence(ctx context.Context, botID ports.BotID, opts ports.StartOpts, fence ports.HostFence) (ports.RunID, error) {
	return s.restartWithAuthority(ctx, botID, opts, &fence)
}

func (s *Service) RestartBot(ctx context.Context, botID ports.BotID, opts ports.StartOpts, fence *ports.HostFence) (ports.RunID, error) {
	return s.restartWithAuthority(ctx, botID, opts, fence)
}

func (s *Service) ensureCurrentHostFence(ctx context.Context, botID ports.BotID, fence ports.HostFence) error {
	host := fence.HostID
	if cur, err := s.d.Hosts.IsCurrent(ctx, fence); err != nil || !cur {
		return hostSuperseded(botID, host)
	}
	h, err := botHost(ctx, s, botID)
	if err != nil {
		return up(err)
	}
	if h != host {
		return hostSuperseded(botID, host)
	}
	if cur, err := s.d.Hosts.IsCurrent(ctx, fence); err != nil || !cur {
		return hostSuperseded(botID, host)
	}
	return nil
}

func (s *Service) checkFence(ctx context.Context, botID ports.BotID, fence *ports.HostFence) error {
	if fence == nil {
		return nil
	}
	return s.ensureCurrentHostFence(ctx, botID, *fence)
}

func (s *Service) restartWithAuthority(ctx context.Context, botID ports.BotID, opts ports.StartOpts, fence *ports.HostFence) (ports.RunID, error) {
	guard, err := s.d.Locks.LockBot(ctx, botID)
	if err != nil {
		return "", up(err)
	}
	defer guard.Unlock()
	if err := s.checkFence(ctx, botID, fence); err != nil {
		return "", err
	}
	bot, err := fetchBot(ctx, s, botID)
	if err != nil {
		return "", up(err)
	}
	if bot == nil {
		return "", notFound("bot")
	}
	if kinds.IsAPI(bot.Kind) {
		return "", conflict("api_bot_restart_unsupported", map[string]any{"bot_id": botID})
	}
	if err := s.checkFence(ctx, botID, fence); err != nil {
		return "", err
	}
	if err := lcaux.RefuseDefaultSession(*bot); err != nil {
		return "", err
	}
	if opts.ExpectedRestartRun != nil {
		expected := *opts.ExpectedRestartRun
		run, err := activeRun(ctx, s, botID)
		if err != nil {
			return "", up(err)
		}
		if run == nil || run.ID != expected || run.State != "running" {
			return "", conflict("restart_run_changed", map[string]any{"expected_run_id": expected})
		}
		sid := str(run.NativeSessionID)
		if strings.TrimSpace(sid) == "" {
			return "", cannotResume(botID, "no_session_id")
		}
		opts.ResumeNative, opts.ResumeRequired, opts.ResumeSession = true, true, &sid
	}
	if bot.ManagedBy == "child" {
		return "", conflict("child_restarts_in_pane", map[string]any{"bot_id": botID, "message": "子 agent 的 pane 是父 agent 開的，daemon 不能 stop + start：由父 bot 用 herdr 重開。"})
	}
	if opts.RequireIdle {
		why, err := s.busyReasonLocked(ctx, botID, opts.RefuseBackgroundJobs)
		if err != nil {
			return "", err
		}
		if why != nil {
			return "", notIdle(botID, *why)
		}
	}
	if opts.RequireNoQueued {
		var queued *db.Turn
		if err := s.read(func(q db.CoreConn) (err error) {
			queued, err = db.QueuedTurnForBot(ctx, q, botID)
			return err
		}); err != nil {
			return "", up(err)
		}
		if queued != nil {
			return "", notIdle(botID, "turn_queued")
		}
	}
	if opts.RequireEmptyComposer {
		why, err := s.composerHeldLocked(ctx, *bot)
		if err != nil {
			return "", err
		}
		if why != "" {
			return "", notIdle(botID, why)
		}
	}
	if opts.ResumeNative && opts.ResumeRequired {
		host, err := botHost(ctx, s, botID)
		if err != nil {
			return "", up(err)
		}
		_, why, err := s.NativeResumePlan(ctx, *bot, host, true, opts.ResumeSession)
		if err != nil {
			return "", err
		}
		if why != nil && (opts.ExpectedRestartRun != nil || why.Reason != "no_session_id" || s.unsettledFork(ctx, botID) == nil) {
			return "", cannotResume(botID, why.Reason)
		}
	}
	var stopping *string
	if run, err := activeRun(ctx, s, botID); err != nil {
		return "", up(err)
	} else if run != nil {
		stopping = &run.ID
	}
	nudge := s.d.Nudges.BusyBeforeRestart(ctx, *bot, opts.ResumeNative)
	host, err := botHost(ctx, s, botID)
	if err != nil {
		return "", up(err)
	}
	if err := s.checkFence(ctx, botID, fence); err != nil {
		return "", err
	}
	payload := map[string]any{"opts": opts, "from_run_id": orNil(stopping), "bot_name": bot.Name}
	intent, err := s.d.Intents.PrepareIntent(ctx, botID, host, payload, RestartIntentTTLSecs)
	if err != nil {
		return "", upstream("cannot record the restart intent: " + err.Error())
	}
	runID, err := s.restartStopAndStart(ctx, guard, botID, opts, stopping, fence)
	s.settleRestartIntent(ctx, intent, err)
	if err == nil && nudge != nil {
		s.d.Nudges.Arm(ctx, *bot, runID, *nudge)
	}
	return runID, err
}

func (s *Service) settleRestartIntent(ctx context.Context, intent string, res error) {
	var out error
	var lc *ports.LcError
	switch {
	case res == nil:
		out = s.d.Intents.CompleteIntent(ctx, intent)
	case errors.As(res, &lc) && lc.Kind == ports.LcUncommitted && lc.Body["start_error"] == nil:
		out = s.d.Intents.CompleteIntent(ctx, intent)
	case errors.As(res, &lc) && lc.Kind == ports.LcConflict && (lc.Body["reason"] == "not_idle" || lc.Body["reason"] == "no_longer_idle" || lc.Body["reason"] == "restart_run_changed"):
		out = s.d.Intents.AbandonIntent(ctx, intent, "refused before anything was stopped")
	default:
		out = s.d.Intents.FailIntent(ctx, intent, debugError(res))
	}
	if out != nil {
		slog.Warn("could not settle the restart intent; boot recovery will verify it", "intent", intent, "error", out)
	}
}

func debugError(err error) string { return err.Error() }

func (s *Service) musePlanPreflight(ctx context.Context, botID ports.BotID) error {
	if s.d.PlanFor == nil {
		return nil
	}
	bot, err := fetchBot(ctx, s, botID)
	if err != nil {
		return up(err)
	}
	if bot == nil || bot.Kind != muse.Kind {
		return nil
	}
	host, err := botHost(ctx, s, botID)
	if err != nil {
		return up(err)
	}
	plan, ok := s.d.PlanFor(host, bot.Kind, bot.Identity)
	if !ok {
		return nil
	}
	configured := ""
	if bot.Model != nil {
		configured = strings.TrimSpace(*bot.Model)
	}
	extraArgs := append(append([]string{}, IdentityArgs(ctx, s.d.Identities, *bot, host)...), botArgs(*bot)...)
	if msg := muse.ArgsOverrideRefusal(plan, configured, extraArgs); msg != "" {
		return &ports.LcError{Kind: ports.LcBad, Message: msg}
	}
	effective := muse.EffectiveModel(configured, extraArgs)
	cachedDefault := ""
	if effective == "" && s.d.CachedModels != nil {
		if list, found := s.d.CachedModels(host, bot.Kind, bot.Identity); found {
			cachedDefault = muse.DefaultModelOf(list)
		}
	}
	if msg := muse.PlanStartRefusal(plan, true, effective, cachedDefault); msg != "" {
		return &ports.LcError{Kind: ports.LcBad, Message: msg}
	}
	return nil
}

func (s *Service) restartStopAndStart(ctx context.Context, guard ports.BotLockGuard, botID ports.BotID, opts ports.StartOpts, stopping *string, fence *ports.HostFence) (ports.RunID, error) {
	release := s.d.Holds.BeginHold(botID)
	held := true
	defer func() {
		if held {
			release()
		}
	}()
	if err := s.checkFence(ctx, botID, fence); err != nil {
		return "", err
	}
	if err := s.musePlanPreflight(ctx, botID); err != nil {
		return "", err
	}
	var stopped bool
	var err error
	if opts.RequireIdle {
		stopped, err = s.d.Stopper.StopForRestartIfIdleLocked(ctx, guard, opts.RefuseBackgroundJobs, fence)
	} else {
		stopped, err = s.d.Stopper.StopForRestartLocked(ctx, guard, fence)
	}
	var lc *ports.LcError
	switch {
	case err == nil && !stopped && opts.ExpectedRestartRun != nil:
		return "", conflict("restart_run_changed", map[string]any{"expected_run_id": *opts.ExpectedRestartRun})
	case err != nil && errors.As(err, &lc) && lc.Kind == ports.LcConflict && lc.Body["reason"] == "no_longer_idle":
		why := "working"
		if w, werr := s.busyReasonLocked(ctx, botID, opts.RefuseBackgroundJobs); werr == nil && w != nil {
			why = *w
		}
		return "", notIdle(botID, why)
	case err != nil:
		return "", err
	}
	if err := s.checkFence(ctx, botID, fence); err != nil {
		return "", err
	}
	runID, err := s.RestartStart(ctx, botID, opts, fence)
	release()
	held = false
	if err == nil {
		return runID, nil
	}
	if errors.As(err, &lc) && lc.Kind == ports.LcUncommitted {
		if r, ok := lc.Body["run_id"].(string); ok {
			s.FlushOnceRunning(ctx, botID, r)
		}
		return "", err
	}
	var unlabelled error
	if stopping != nil {
		unlabelled = s.LeftDownByRestart(ctx, botID, *stopping)
	}
	s.d.Queue.RevokeOrphanedQueuedTurns(ctx, botID, "重啟之後沒能把 bot 開回來")
	if unlabelled != nil {
		u := ports.NewLcUncommitted("restart_state_uncommitted", *stopping, "重啟停掉了 bot、沒能開回來；舊 run 改不成 exited（還記著使用者要它停），已排重試", unlabelled.Error())
		u.Body["start_error"] = debugError(err)
		return "", u
	}
	return "", err
}

func (s *Service) LeftDownByRestart(ctx context.Context, botID ports.BotID, runID ports.RunID) error {
	var moved runstate.Moved
	err := s.write(ctx, func(q db.CoreConn) (err error) {
		moved, err = runstate.Relabel(ctx, q, runID, "stopped", "exited")
		return err
	})
	if err != nil {
		s.d.Settle.Schedule(runID, runstate.Settle{Kind: runstate.SettleRelabel, From: "stopped", To: "exited"})
		return err
	}
	if moved == runstate.Applied {
		slog.Warn("restart stopped the bot but could not start it again; recorded as exited, not as a user stop", "bot", botID, "run", runID)
		s.notify(ctx, botID)
	}
	return nil
}

func (s *Service) RestartStart(ctx context.Context, botID ports.BotID, opts ports.StartOpts, fence *ports.HostFence) (ports.RunID, error) {
	runID, err := s.startLocked(ctx, botID, opts, fence)
	var lc *ports.LcError
	if err == nil || opts.ExpectedRestartRun != nil || !errors.As(err, &lc) || lc.Kind != ports.LcConflict || lc.Body["reason"] != "active run already exists" {
		return runID, err
	}
	run, rerr := activeRun(ctx, s, botID)
	if rerr != nil {
		return "", up(rerr)
	}
	if run == nil {
		return s.startLocked(ctx, botID, opts, fence)
	}
	bot, berr := fetchBot(ctx, s, botID)
	if berr != nil {
		return "", up(berr)
	}
	if bot == nil {
		return "", notFound("bot")
	}
	if s.d.Stopper.RunAlive(ctx, *run) {
		return "", err
	}
	slog.Warn("restart found a run with no live pane in its way; ending it and starting again", "bot", bot.Name, "run", run.ID, "pane", run.PaneID)
	s.d.Exits.MarkRunExited(ctx, run.ID, "its pane was gone when the bot restarted")
	return s.startLocked(ctx, botID, opts, fence)
}

type callerHeldGuard struct{ bot ports.BotID }

func (g callerHeldGuard) BotID() ports.BotID { return g.bot }
func (g callerHeldGuard) Held() bool         { return true }
func (g callerHeldGuard) Unlock()            {}

func (s *Service) ResumeCredentialRotationLocked(ctx context.Context, botID ports.BotID, opts ports.StartOpts, fromRun ports.RunID) error {
	bot, err := fetchBot(ctx, s, botID)
	if err != nil {
		return up(err)
	}
	if bot == nil {
		return notFound("bot")
	}
	if err := lcaux.RefuseDefaultSession(*bot); err != nil {
		return err
	}
	_, err = s.restartStopAndStart(ctx, callerHeldGuard{botID}, botID, opts, &fromRun, nil)
	return err
}

func (s *Service) ResumeRestartLocked(ctx context.Context, botID ports.BotID, opts ports.StartOpts, fromRun *string) error {
	run, err := activeRun(ctx, s, botID)
	if err != nil {
		return up(err)
	}
	if run != nil && run.State == "stopping" {
		if _, err := s.d.Stopper.StopForRestartLocked(ctx, callerHeldGuard{botID}, nil); err != nil {
			return err
		}
	}
	if fromRun != nil {
		if err := s.LeftDownByRestart(ctx, botID, *fromRun); err != nil {
			return up(err)
		}
	}
	release := s.d.Holds.BeginHold(botID)
	opts.RequireIdle = false
	_, err = s.RestartStart(ctx, botID, opts, nil)
	release()
	return err
}
