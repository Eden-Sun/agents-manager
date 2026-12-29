package stuckturns

import (
	"context"
	"log/slog"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/kinds"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

type CloseWhy struct {
	SessionPaused bool
	Idle          time.Duration
}

func (s *Service) Sweep(ctx context.Context, host *string) []ports.TurnID {
	return s.SweepAt(ctx, host, s.d.Clock.MonoNow(), IdleThreshold())
}

type candidate struct{ turn, run, bot, status string }

func (s *Service) candidates(ctx context.Context, host *string) ([]candidate, error) {
	var out []candidate
	err := s.d.Store.Read(func(q db.CoreConn) error {
		rows, err := q.QueryContext(ctx, `SELECT t.id, r.id, r.bot_id, r.agent_status
           FROM turns t
           JOIN runs r ON r.id = t.run_id
           JOIN bots b ON b.id = r.bot_id
           JOIN projects p ON p.id = b.project_id
          WHERE t.status = 'in_flight' AND r.state = 'running' AND (? IS NULL OR p.host = ?)
            AND p.handed_off_to IS NULL
            AND b.kind NOT IN `+kinds.APISQLList+`
          ORDER BY t.rowid`, host, host)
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

func (s *Service) SweepAt(ctx context.Context, host *string, now ports.MonoTime, threshold time.Duration) []ports.TurnID {
	rows, err := s.candidates(ctx, host)
	if err != nil {
		slog.Warn("stuck turn sweep: could not list in-flight turns", "error", err)
		return nil
	}
	var closed []ports.TurnID
	for _, c := range rows {
		if id, ok := s.sweepOne(ctx, c, now, threshold); ok {
			closed = append(closed, id)
		}
	}
	s.healSweep(ctx, host)
	return closed
}

func (s *Service) idleAtLeast(run ports.RunID, now ports.MonoTime, threshold time.Duration) (time.Duration, bool) {
	d, ok := s.timers.IdleFor(run, now)
	return d, ok && d >= threshold
}

func (s *Service) sweepOne(ctx context.Context, c candidate, now ports.MonoTime, threshold time.Duration) (ports.TurnID, bool) {
	s.timers.Observe(c.run, c.status, now)
	if _, ok := s.idleAtLeast(c.run, now, threshold); !ok {
		return "", false
	}
	guard, ok := s.d.Locks.TryLockBot(c.bot)
	if !ok {
		slog.Warn("stuck turn sweep: bot lock is busy; skipping this bot until the next round", "bot", c.bot, "turn", c.turn)
		return "", false
	}
	defer guard.Unlock()
	var run *db.Run
	var turn *db.Turn
	var bot *db.Bot
	if err := s.d.Store.Read(func(q db.CoreConn) (err error) {
		if run, err = db.Fetch[db.Run](ctx, q, c.run); err != nil || run == nil {
			return err
		}
		if turn, err = db.InFlightTurn(ctx, q, c.run); err != nil || turn == nil {
			return err
		}
		bot, err = db.Fetch[db.Bot](ctx, q, c.bot)
		return err
	}); err != nil || run == nil || turn == nil {
		return "", false
	}
	s.timers.Observe(c.run, run.AgentStatus, now)
	if run.State != "running" || run.AgentStatus != "idle" {
		return "", false
	}
	idle, ok := s.idleAtLeast(c.run, now, threshold)
	if !ok || turn.ID != c.turn {
		return "", false
	}
	if active, err := s.HookActiveWithin(ctx, c.bot, threshold); err == nil && active {
		s.timers.Observe(c.run, "working", now)
		return "", false
	}
	if bot != nil && bot.Kind == "agy" {
		hold, err := s.d.Host.AgyHolds(ctx, *run, turn.ID)
		if err != nil {
			slog.Debug("agy pane unreadable; stuck-turn sweep leaves the turn in flight", "turn", turn.ID, "error", err)
			return "", false
		}
		if hold {
			slog.Debug("agy is not fully idle; stuck-turn sweep leaves the turn in flight", "turn", turn.ID)
			return "", false
		}
	}
	if StuckFor(idle, turnAge(*turn, s.wallAt(now))) < threshold {
		return "", false
	}
	stuck := StuckFor(idle, turnAge(*turn, s.wallAt(now)))
	closedTurn, err := s.closeStuck(ctx, *run, *turn, CloseWhy{Idle: stuck})
	if err != nil {
		slog.Warn("could not close a stuck turn", "turn", turn.ID, "error", err)
		return "", false
	}
	if !closedTurn {
		return "", false
	}
	if err := s.d.Host.FlushQueuedLocked(ctx, guard); err != nil {
		slog.Warn("queued prompt flush after closing a stuck turn failed", "bot", c.bot, "error", err)
	}
	return turn.ID, true
}

func (s *Service) HookActiveWithin(ctx context.Context, botID ports.BotID, threshold time.Duration) (bool, error) {
	since := db.IsoIn(-int64(threshold / time.Second))
	var active bool
	err := s.d.Store.Read(func(q db.CoreConn) error {
		rows, err := q.QueryContext(ctx, `SELECT EXISTS(SELECT 1 FROM hook_events WHERE bot_id = ? AND processed_at >= ?
            AND COALESCE(json_extract(body_json, '$.payload.hook_event_name'), '') NOT IN ('SessionStart', 'StatusLine', 'UserPromptSubmit', 'Notification'))`, botID, since)
		if err != nil {
			return err
		}
		defer rows.Close()
		if rows.Next() {
			if err := rows.Scan(db.StrictDests(&active)...); err != nil {
				return err
			}
		}
		return rows.Err()
	})
	return active, err
}

func (s *Service) CloseAfterSessionPaused(ctx context.Context, runID ports.RunID, expectedTurn ports.TurnID) (ports.TurnID, bool) {
	var botID string
	if err := s.d.Store.Read(func(q db.CoreConn) error {
		run, err := db.Fetch[db.Run](ctx, q, runID)
		if err == nil && run != nil {
			botID = run.BotID
		}
		return err
	}); err != nil || botID == "" {
		return "", false
	}
	guard, err := s.d.Locks.LockBot(ctx, botID)
	if err != nil {
		return "", false
	}
	defer guard.Unlock()
	var run *db.Run
	var bot *db.Bot
	var turn *db.Turn
	if err := s.d.Store.Read(func(q db.CoreConn) (err error) {
		if run, err = db.Fetch[db.Run](ctx, q, runID); err != nil || run == nil {
			return err
		}
		if bot, err = db.Fetch[db.Bot](ctx, q, run.BotID); err != nil || bot == nil {
			return err
		}
		turn, err = db.InFlightTurn(ctx, q, runID)
		return err
	}); err != nil || run == nil || bot == nil || turn == nil {
		return "", false
	}
	if run.State != "running" || run.AgentStatus != "idle" || kinds.IsAPI(bot.Kind) || turn.ID != expectedTurn {
		return "", false
	}
	done, err := s.closeStuck(ctx, *run, *turn, CloseWhy{SessionPaused: true})
	if err != nil {
		slog.Warn("could not close the turn after the session-paused menu closed", "turn", turn.ID, "error", err)
		return "", false
	}
	if !done {
		return "", false
	}
	if err := s.d.Host.FlushQueuedLocked(ctx, guard); err != nil {
		slog.Warn("queued prompt flush after a session-paused close failed", "bot", run.BotID, "error", err)
	}
	return turn.ID, true
}
