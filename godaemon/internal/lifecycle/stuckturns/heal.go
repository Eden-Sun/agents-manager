package stuckturns

import (
	"context"
	"log/slog"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/kinds"
)

func (s *Service) healCandidates(ctx context.Context, host *string) ([]candidate, error) {
	var out []candidate
	err := s.d.Store.Read(func(q db.CoreConn) error {
		rows, err := q.QueryContext(ctx, `SELECT t.id, r.id, r.bot_id, r.agent_status
           FROM runs r
           JOIN bots b ON b.id = r.bot_id
           JOIN projects p ON p.id = b.project_id
           JOIN turns t ON t.id = (SELECT t2.id FROM turns t2 WHERE t2.run_id = r.id ORDER BY t2.rowid DESC LIMIT 1)
          WHERE r.state = 'running' AND r.agent_status = 'idle' AND t.status = 'failed' AND t.delivery = 'unknown' AND t.delivery_verified = 0
            AND (? IS NULL OR p.host = ?)
            AND p.handed_off_to IS NULL
            AND b.kind NOT IN `+kinds.APISQLList+`
            AND NOT EXISTS(SELECT 1 FROM turns ti WHERE ti.run_id = r.id AND ti.status = 'in_flight')
          ORDER BY r.rowid`, host, host)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var c candidate
			if err := rows.Scan(db.StrictDests(&c.turn, &c.run, &c.bot, &c.status)...); err != nil {
				return err
			}
			out = append(out, c)
		}
		return rows.Err()
	})
	return out, err
}

func (s *Service) healSweep(ctx context.Context, host *string) {
	rows, err := s.healCandidates(ctx, host)
	if err != nil {
		slog.Warn("failed-paste heal sweep: could not list candidates", "error", err)
		return
	}
	for _, c := range rows {
		s.healOne(ctx, c)
	}
}

func (s *Service) healOne(ctx context.Context, c candidate) {
	guard, ok := s.d.Locks.TryLockBot(c.bot)
	if !ok {
		return
	}
	defer guard.Unlock()
	var run *db.Run
	var turn *db.Turn
	if err := s.d.Store.Read(func(q db.CoreConn) (err error) {
		if run, err = db.Fetch[db.Run](ctx, q, c.run); err != nil || run == nil {
			return err
		}
		turn, err = db.Fetch[db.Turn](ctx, q, c.turn)
		return err
	}); err != nil || run == nil || turn == nil {
		slog.Warn("failed-paste heal sweep: could not fetch the candidate; next sweep retries", "bot", c.bot, "turn", c.turn, "error", err)
		return
	}
	if run.State != "running" || run.AgentStatus != "idle" || turn.ID != c.turn {
		return
	}
	if err := s.d.Host.HealFailedPaste(ctx, *run, *turn); err != nil {
		slog.Warn("failed-paste heal could not run", "bot", c.bot, "turn", c.turn, "error", err)
	}
}
