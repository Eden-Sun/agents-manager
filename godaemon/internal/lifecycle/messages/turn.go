package messages

import (
	"context"
	"log/slog"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/eventbus"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

var turnEventBackoff = [...]time.Duration{2 * time.Second, 5 * time.Second, 15 * time.Second, 30 * time.Second, 60 * time.Second}

type turnRetry struct {
	attempt int
	pending uint64
}

func (s *Service) EmitTurn(ctx context.Context, turnID ports.TurnID) {
	ctx = context.WithoutCancel(ctx)
	var turn *db.Turn
	var bot ports.BotID
	err := s.d.Store.Read(func(q db.CoreConn) error {
		var err error
		turn, bot, err = db.TurnWithOwner(ctx, q, turnID)
		return err
	})
	if err != nil {
		slog.Warn("could not read turn owner; event and queue wake-up will be retried", "turn", turnID, "error", err)
		s.scheduleTurnRetry(turnID)
		return
	}
	s.clearTurnRetry(turnID)
	if turn == nil {
		return
	}
	if turn.Status == "completed" || turn.Status == "completed_fallback" {
		s.d.Hooks.ChildDoneAfterCompletedTurn(turn.ID)
	}
	if err := s.d.Bus.Emit(ctx, eventbus.KindTurnUpdated, map[string]any{"bot_id": bot, "turn": WireTurn(*turn)}); err != nil {
		slog.Warn("turn_updated not emitted", "turn", turn.ID, "error", err)
	}
	s.d.Turns.Send(eventbus.TurnEvent{BotID: bot, TurnID: turn.ID, Status: turn.Status, Delivery: turn.Delivery})
	if turn.Status == "in_flight" || turn.Status == "queued" {
		return
	}
	if turn.CompletedAt != nil {
		if err := s.d.Status.BotStatusChanged(ctx, bot); err != nil {
			slog.Warn("bot_status not emitted", "bot", bot, "error", err)
		}
	}
	s.d.Hooks.ScheduleFlushQueued(bot)
	s.d.Hooks.ScheduleDeferredLive(bot)
}

func (s *Service) TurnChanged(ctx context.Context, turnID ports.TurnID) error {
	s.EmitTurn(ctx, turnID)
	return nil
}

func (s *Service) clearTurnRetry(turnID ports.TurnID) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.retries, turnID)
}

func (s *Service) claimTurnRetry(turnID ports.TurnID) (uint64, time.Duration, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r := s.retries[turnID]
	if r == nil {
		r = &turnRetry{}
		s.retries[turnID] = r
	}
	if r.pending != 0 {
		return 0, 0, false
	}
	delay := turnEventBackoff[min(r.attempt, len(turnEventBackoff)-1)]
	r.attempt++
	s.retrySeq++
	r.pending = s.retrySeq
	return r.pending, delay, true
}

func (s *Service) takeTurnRetry(turnID ports.TurnID, generation uint64) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	r := s.retries[turnID]
	if r == nil || r.pending != generation {
		return false
	}
	r.pending = 0
	return true
}

func (s *Service) scheduleTurnRetry(turnID ports.TurnID) {
	generation, delay, ok := s.claimTurnRetry(turnID)
	if !ok {
		return
	}
	timer := s.d.Clock.NewTimer(delay)
	s.d.Tasks.Go(context.Background(), "turn-event-retry", func(ctx context.Context) {
		defer timer.Stop()
		select {
		case <-ctx.Done():
		case <-timer.C():
			if s.takeTurnRetry(turnID, generation) {
				s.EmitTurn(ctx, turnID)
			}
		}
	})
}
