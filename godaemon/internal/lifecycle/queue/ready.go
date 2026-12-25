package queue

import (
	"context"
	"log/slog"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
)

const (
	readyRecheck     = 5 * time.Second
	sqlRunHasTurns   = "SELECT EXISTS(SELECT 1 FROM turns WHERE run_id=?)"
	sqlUnknownToIdle = "UPDATE runs SET agent_status='idle' WHERE id=? AND state='running' AND agent_status='unknown'"
)

func (s *Service) holdUntilReady(ctx context.Context, p *flushPass) (bool, error) {
	if p.run.AgentStatus != "unknown" {
		return false, nil
	}
	var used bool
	if err := s.read(func(q db.CoreConn) (err error) {
		used, err = queryBool(ctx, q, sqlRunHasTurns, p.run.ID)
		return err
	}); err != nil || used {
		return err != nil, err
	}
	idle, err := s.d.Gates.PaneIdle(ctx, p.run)
	if err != nil || !idle {
		slog.Info("run 剛起來、agent 還沒報 idle：排隊的 prompt 等它就緒再送", "bot", p.bot, "turn", p.turn.ID, "run", p.run.ID, "error", err)
		s.ScheduleFlushRetry(p.bot, readyRecheck)
		return true, nil
	}
	if err := s.d.Store.Write(ctx, func(q db.CoreConn) error {
		_, err := q.ExecContext(ctx, sqlUnknownToIdle, p.run.ID)
		return err
	}); err != nil {
		s.ScheduleFlushRetry(p.bot, readyRecheck)
		return true, err
	}
	again, err := s.activeRun(ctx, p.bot)
	if err != nil || again == nil || again.ID != p.run.ID || again.State != "running" || again.AgentStatus != "idle" {
		s.ScheduleFlushRetry(p.bot, readyRecheck)
		return true, err
	}
	p.run = *again
	if err := s.d.Status.BotStatusChanged(ctx, p.bot); err != nil {
		slog.Warn("bot_status not emitted", "bot", p.bot, "error", err)
	}
	return false, nil
}
