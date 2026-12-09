package events

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/messages"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

const (
	blockedSettleFirst  = 600 * time.Millisecond
	blockedSettleSecond = 1200 * time.Millisecond
)

func (s *StatusPath) react(ctx context.Context, host, session string, run db.Run, prev, status string) {
	d := s.d
	if status == "working" || status == "blocked" {
		if d.Stall != nil {
			d.Stall.CancelStall(ctx, run.ID)
		}
	}
	if status == "idle" || status == "working" || status == "blocked" {
		if d.Nudge != nil {
			d.Nudge.PokeResumeNudge(run.BotID)
		}
	}
	if prev != "blocked" && status == "blocked" {
		s.onBlocked(ctx, run)
	}
	if prev == "blocked" && status != "blocked" && d.BlockedReasons != nil {
		d.BlockedReasons.Forget(run.ID)
	}
	if prev != "idle" && status == "idle" && d.SessionPause != nil {
		d.SessionPause.OnIdle(run)
	}
	if prev == "blocked" && status != "blocked" && d.ChildAlerts != nil {
		d.ChildAlerts.Forget(run.BotID)
	}
	if prev != "working" && status == "working" && d.ExternalTurns != nil {
		if has, err := d.Store.InFlightTurn(ctx, run.ID); err == nil && !has {
			d.ExternalTurns.Begin(ctx, run)
		}
	}
	if host != LocalHost && ((prev == "working" && status == "idle") || (prev != "blocked" && status == "blocked")) && d.RemoteDrain != nil {
		s.drainRemote(ctx, host, run.BotID)
	}
	if status != "idle" {
		if d.Fallback != nil {
			d.Fallback.Disarm(ctx, run.ID)
		}
		if d.Prompt != nil {
			d.Prompt.Forget(run.ID)
		}
		if d.Composer != nil {
			d.Composer.OnNotIdle(run)
		}
	} else if prev != "idle" {
		if d.Prompt != nil {
			d.Prompt.OnIdle(run)
		}
		if d.Composer != nil {
			d.Composer.OnIdle(run)
		}
	}

	inflight := false
	switch {
	case prev == "working" && status == "idle":
		inflight = true
	case prev == "blocked" && status == "idle":
		has, err := d.Store.InFlightTurn(ctx, run.ID)
		inflight = err == nil && has
	}
	if inflight {
		if d.Fallback != nil {
			d.Fallback.Arm(ctx, run.ID, run.BotID)
		}
		s.flushQueue(run.BotID)
	} else if prev != "idle" && status == "idle" {
		s.flushQueue(run.BotID)
	}
	if prev != "idle" && status == "idle" && run.Adopted != 0 && d.Transcript != nil {
		d.Transcript.Spawn(run.ID, run.BotID)
	}
}

func (s *StatusPath) flushQueue(bot string) {
	if s.d.Queue != nil {
		s.d.Queue.FlushQueued(ports.BotID(bot))
		s.d.Queue.DeferredLive(ports.BotID(bot))
	}
	if s.d.Restart != nil {
		s.d.Restart.Schedule(bot)
	}
}

func (s *StatusPath) drainRemote(ctx context.Context, host, bot string) {
	dctx, cancel := context.WithTimeout(ctx, messages.DrainBudget)
	defer cancel()
	_, err := s.d.RemoteDrain.DrainCoalesced(dctx, host, bot)
	switch {
	case err == nil:
	case errors.Is(dctx.Err(), context.DeadlineExceeded):
		slog.Warn("remote drain timed out", "host", host, "bot_id", bot)
	default:
		slog.Warn("remote drain failed", "host", host, "bot_id", bot, "error", err)
	}
}

func (s *StatusPath) onBlocked(ctx context.Context, run db.Run) {
	d := s.d
	if d.Survey != nil {
		s.d.Tasks.Go(context.WithoutCancel(ctx), "dismiss survey", func(task context.Context) {
			d.Survey.DismissSurveyIfShown(task, run)
		})
	}
	if kind, err := d.Store.BotKind(ctx, run.BotID); err == nil && kind == "grok" && d.CodexNotice != nil {
		d.CodexNotice.ScheduleCodexNoticeCapture(run.BotID, run.ID)
	}
	if d.ChildAlerts != nil {
		d.ChildAlerts.OnChildBlocked(run)
	}
	if d.DangerousBlock != nil {
		d.DangerousBlock.OnBlocked(run)
	}
	if d.CodexMigration != nil {
		d.CodexMigration.OnBlocked(run)
	}
	s.d.Tasks.Go(context.WithoutCancel(ctx), "blocked settle", func(task context.Context) {
		s.settleBlocked(task, run.ID)
	})
}

func (s *StatusPath) settleBlocked(ctx context.Context, runID string) {
	d := s.d
	if !sleep(ctx, blockedSettleFirst) {
		return
	}
	fresh, err := d.Store.RunByID(ctx, runID)
	if err != nil || fresh == nil || fresh.AgentStatus != "blocked" {
		return
	}
	if d.BlockedReasons != nil {
		d.BlockedReasons.Observe(ctx, *fresh)
	}
	if d.CodexQuestions != nil {
		d.CodexQuestions.Observe(ctx, *fresh)
	}
	if d.FalseBlocked != nil {
		if settled, err := d.FalseBlocked.SettleFalseBlocked(ctx, *fresh); err == nil && settled {
			return
		}
	}
	if !sleep(ctx, blockedSettleSecond) {
		return
	}
	again, err := d.Store.RunByID(ctx, runID)
	if err != nil || again == nil || again.AgentStatus != "blocked" || d.FalseBlocked == nil {
		return
	}
	_, _ = d.FalseBlocked.SettleFalseBlocked(ctx, *again)
}
