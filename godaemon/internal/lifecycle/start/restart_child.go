package start

import (
	"context"
	"database/sql"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/herdr"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/kinds"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/resumecontext"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/runstate"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/stop"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/runners/runaux"
)

const childSettle = 500 * time.Millisecond

func (s *Service) RestartChildInPane(ctx context.Context, botID ports.BotID) (ports.RunID, error) {
	return s.RestartChildInPaneWith(ctx, botID, false)
}

func (s *Service) RestartChildInPaneWith(ctx context.Context, botID ports.BotID, requireIdle bool) (ports.RunID, error) {
	guard, err := s.d.Locks.LockBot(ctx, botID)
	if err != nil {
		return "", up(err)
	}
	defer guard.Unlock()
	if requireIdle {
		why, err := s.busyReasonLocked(ctx, botID, false)
		if err != nil {
			return "", err
		}
		if why != nil {
			return "", notIdle(botID, *why)
		}
	}
	bot, err := fetchBot(ctx, s, botID)
	if err != nil {
		return "", up(err)
	}
	if bot == nil {
		return "", notFound("bot")
	}
	if bot.ManagedBy != "child" {
		return "", bad("這不是 agent spawn 出來的子 agent")
	}
	run, err := activeRun(ctx, s, botID)
	if err != nil {
		return "", up(err)
	}
	if run == nil {
		return "", notFound("run")
	}
	if run.PaneID == nil {
		return "", bad("這個子 agent 的 run 沒有記到 pane")
	}
	paneID := *run.PaneID
	host, err := botHost(ctx, s, botID)
	if err != nil {
		return "", up(err)
	}
	client, fence, err := s.d.Child.ClientForRun(ctx, *run)
	if err != nil {
		return "", err
	}
	target, err := s.d.Child.ExecutionTarget(ctx, client, *run, *bot)
	if err != nil {
		return "", err
	}
	agent := bot.Name
	if run.AgentName != nil {
		agent = *run.AgentName
	}
	ctx = context.WithoutCancel(ctx)
	if err := s.d.ChildSafety.RecordRetirementGrace(ctx, botID); err != nil {
		return "", upstream("cannot record child restart grace: " + err.Error())
	}
	if requireIdle {
		if n, ok := s.d.Jobs.Known(run.ID); ok && n > 0 {
			return "", conflict("not_idle", map[string]any{"bot_id": botID, "busy": "background_jobs", "background_jobs": n})
		}
	}
	var moved runstate.Moved
	if err := s.write(ctx, func(q db.CoreConn) (err error) {
		if requireIdle {
			moved, err = stop.AdmitIdleStop(ctx, q, run.ID, botID, true, nil)
		} else {
			moved, err = runstate.Transition(ctx, q, run.ID, runstate.Live, "stopping", nil)
		}
		return err
	}); err != nil {
		return "", up(err)
	}
	if moved == runstate.Lost {
		s.notify(ctx, botID)
		if requireIdle {
			why := "working"
			if w, werr := s.busyReasonLocked(ctx, botID, false); werr == nil && w != nil {
				why = *w
			}
			return "", notIdle(botID, why)
		}
		return "", bad("這個子 agent 的 pane 已經被關掉了")
	}
	s.notify(ctx, botID)
	if err := s.d.Stopper.FailInFlight(ctx, run.ID, "restarted to apply the CLI update"); err != nil {
		return "", s.d.Stopper.TurnUnwritable(ctx, botID, run.ID, "重啟", err)
	}
	for i := 0; i < 2; i++ {
		_ = client.AgentSendKeys(target, []string{"ctrl+c"})
		if err := s.sleep(ctx, childSettle); err != nil {
			return "", up(err)
		}
	}
	empty := false
	for i := 0; i < 20 && !empty; i++ {
		p, err := client.PaneGet(paneID)
		switch {
		case err == nil && p == nil:
			s.d.Exits.MarkRunExited(ctx, run.ID, "子 agent 的 pane 在重啟過程中被關掉")
			s.notify(ctx, botID)
			return "", bad("這個子 agent 的 pane 已經被關掉了")
		case err == nil && p.Agent == nil:
			empty = true
			continue
		}
		if err := s.sleep(ctx, childSettle); err != nil {
			return "", up(err)
		}
	}
	if !empty {
		s.d.Stopper.BackToRunning(ctx, run.ID)
		s.notify(ctx, botID)
		return "", upstream("子 agent 十秒內沒有退出，沒有動它的 pane")
	}
	release := s.d.Holds.BeginHold(botID)
	held := true
	defer func() {
		if held {
			release()
		}
	}()
	if err := s.write(ctx, func(q db.CoreConn) (err error) {
		moved, err = runstate.Transition(ctx, q, run.ID, []string{"stopping"}, "stopped", nil)
		return err
	}); err != nil {
		slog.Warn("the child left its pane but its old run could not be recorded as stopped; not restarting", "bot", bot.Name, "run", run.ID, "error", err)
		s.d.Settle.Schedule(run.ID, runstate.Settle{Kind: runstate.SettleReconcile, Stuck: "stopping"})
		s.notify(ctx, botID)
		return "", ports.NewLcUncommitted("stop_state_uncommitted", run.ID, "子 agent 已經退出，但舊 run 的狀態寫不進 DB；沒有重啟，已排重試", err.Error())
	}
	if moved == runstate.Lost {
		s.notify(ctx, botID)
		return "", bad("這個子 agent 的 pane 已經被關掉了")
	}
	args, err := s.d.Child.ChildArgs(ctx, *bot, host)
	if err != nil {
		return "", up(err)
	}
	var resume *resumePlan
	var lastSID, lastTranscript sql.NullString
	found, err := s.queryRow(ctx, sqlLastNativeSession, []any{botID}, &lastSID, &lastTranscript)
	if err != nil {
		return "", up(err)
	}
	if found && lastSID.Valid {
		sid := lastSID.String
		a, why := resumeArgsByKind(bot.Kind, sid)
		if why == "" && s.agyConversationArchived(ctx, *bot, host, sid) {
			why = "conversation_archived"
		}
		if why == "" {
			resume = &resumePlan{SessionID: sid, Args: a}
		} else {
			var failed *string
			if strings.TrimSpace(sid) != "" {
				failed = &sid
			}
			if err := s.ContextLost(ctx, *bot, why, failed); err != nil {
				return "", err
			}
		}
	}
	if resume != nil && kinds.Harness(bot.Kind) == "claude" {
		s.d.Transcripts.RewindAnchor(ctx, resume.SessionID)
	}
	if resume != nil {
		if bot.Kind == "codex" {
			var cwdArgs []string
			if p, err := s.project(ctx, bot.ProjectID); err == nil && p != nil {
				cwdArgs = codexResumeCwdArgs(botArgs(*bot), BotCwd(*bot, *p))
			}
			args = append(append(append([]string(nil), resume.Args...), cwdArgs...), args...)
		} else {
			args = append(args, resume.Args...)
		}
	} else {
		slog.Info("子 agent 沒有可接續的 session，重啟後從新的對話開始", "bot", bot.Name)
	}
	args = append(args, codexPaneGuardArgs(bot.Kind)...)
	if bot.Kind == "codex" && bot.AutoApprove == 0 {
		args = append(args, codexReviewerPinArgs(*bot, args, s.cliVersionOutput(ctx, host, s.d.Effects.CodexVersionProbe(), "codex"))...)
	}
	if err := validateGrokLaunchArgs(bot.Kind, args); err != nil {
		return "", err
	}
	runID := db.NewULID()
	var resumeSID any
	if resume != nil {
		resumeSID = resume.SessionID
	}
	if _, err := s.exec(ctx, sqlInsertChildRun, runID, botID, orNil(run.WorkspaceID), paneID, orNil(run.TabID), agent, orNil(run.HerdrSession), resumeSID, db.Now()); err != nil {
		return "", up(err)
	}
	started := false
	failure := "子 agent 重啟時 agent.start 失敗"
	defer func() {
		if !started {
			s.d.Exits.MarkRunExited(context.WithoutCancel(ctx), runID, failure)
			s.notify(context.WithoutCancel(ctx), botID)
		}
	}()
	if kinds.Harness(bot.Kind) == "claude" && resume != nil {
		model, _ := runaux.ModelEffortFromArgv(bot.Kind, args)
		if err := resumecontext.Restore(ctx, s.d.Store, botID, runID, resume.SessionID, nonEmpty(model)); err != nil {
			return "", up(err)
		}
	}
	release()
	held = false
	for attempt := uint32(0); attempt < 10 && !started; attempt++ {
		_, err := client.AgentStart(agent, kinds.Harness(bot.Kind), paneID, args, 60_000)
		switch {
		case err == nil:
			started = true
		case paneNotReady(err):
			slog.Debug("子 agent 的 pane 還沒回到可用的 shell", "bot", bot.Name, "attempt", attempt, "error", err)
			if serr := s.sleep(ctx, time.Duration(300+200*attempt)*time.Millisecond); serr != nil {
				return "", up(serr)
			}
		case agentNameTaken(err):
			if werr := s.d.ChildSafety.HoldAfterNameTaken(ctx, botID, agent); werr != nil {
				return "", upstream("herdr returned agent_name_taken, and the child retirement reason could not be recorded: " + werr.Error())
			}
			if err := s.write(ctx, func(q db.CoreConn) error {
				_, err := runstate.Transition(ctx, q, runID, []string{"starting"}, "running", nil)
				return err
			}); err != nil {
				return "", up(err)
			}
			started = true
			s.notify(ctx, botID)
			slog.Warn("子 agent 重啟：herdr 說名字還被原 pane 的舊 agent 占著；當作沒重啟、保留 bot", "bot", bot.Name, "run", runID)
			return "", conflict("agent_name_taken", map[string]any{"bot_id": botID, "run_id": runID, "message": "舊 agent 還在原 pane，沒有重啟；由父 bot 用 herdr 重開"})
		default:
			if werr := s.d.ChildSafety.ClearRetirementGrace(ctx, botID); werr != nil {
				return "", upstream("child restart failed and its grace could not be cleared: " + werr.Error())
			}
			return "", up(err)
		}
	}
	if !started {
		failure = "子 agent 的 pane 一直不是可用的 shell"
		return "", upstream(fmt.Sprintf("pane %s never became an available shell", paneID))
	}
	if err := s.write(ctx, func(q db.CoreConn) (err error) {
		moved, err = runstate.Transition(ctx, q, runID, []string{"starting"}, "running", nil)
		return err
	}); err != nil {
		slog.Warn("the child is back but its run could not be recorded as running", "bot", bot.Name, "run", runID, "error", err)
		s.d.Settle.Schedule(runID, runstate.Settle{Kind: runstate.SettleReconcile, Stuck: "starting"})
		s.FlushOnceRunning(ctx, botID, runID)
		s.notify(ctx, botID)
		return "", ports.NewLcUncommitted("start_state_uncommitted", runID, "子 agent 已經在原 pane 裡起來了，但 run 的狀態寫不進 DB；已排重試，會照 herdr 的狀態收斂成 running", err.Error())
	}
	if moved == runstate.Lost {
		s.notify(ctx, botID)
		return "", bad("這個子 agent 的 pane 已經被關掉了")
	}
	if err := s.d.ChildSafety.ClearAfterSuccessfulRestart(ctx, botID); err != nil {
		slog.Warn("child restart succeeded but its prior agent_name_taken hold could not be cleared", "bot", botID, "error", err)
	}
	if err := s.d.ChildSafety.ClearRetirementGrace(ctx, botID); err != nil {
		slog.Warn("child restart succeeded but its hand-off grace could not be cleared", "bot", botID, "error", err)
	}
	until := []herdr.AgentStatus{herdr.StatusIdle, herdr.StatusDone, herdr.StatusBlocked}
	if status, _, err := s.waitReady(ctx, *bot, runID, client, paneID, until); err == nil {
		ready := s.d.Effects.AfterStartResumeMenu(ctx, bot.Kind, runID, status, fence)
		s.d.Effects.SpawnBootVersionRead(ctx, client, fence, bot.Kind, botID, runID, paneID)
		if ready != herdr.StatusUnknown {
			if _, err := s.exec(ctx, sqlChildReadyStatus, string(ready), runID); err != nil {
				slog.Warn("could not record the restarted child's ready status", "bot", bot.Name, "run", runID, "error", err)
			}
		}
	} else {
		slog.Warn("子 agent 重啟後沒等到 ready，run 留著讓對帳接手", "bot", bot.Name, "error", err)
	}
	s.d.Child.SpawnAdoptedCapture(runID, botID)
	s.notify(ctx, botID)
	s.d.Events.Emit(ctx, "bot_changed", nil, map[string]any{"bot_id": botID})
	slog.Info("子 agent 在原本的 pane 裡重啟完成", "bot", bot.Name, "pane", paneID, "run", runID)
	return runID, nil
}
