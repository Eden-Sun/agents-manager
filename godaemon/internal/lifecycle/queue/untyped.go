package queue

import (
	"context"
	"sync"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

type untypedTurns struct {
	mu  sync.Mutex
	ids map[ports.TurnID]struct{}
}

func (u *untypedTurns) add(turn ports.TurnID) {
	u.mu.Lock()
	defer u.mu.Unlock()
	if u.ids == nil {
		u.ids = map[ports.TurnID]struct{}{}
	}
	u.ids[turn] = struct{}{}
}

func (u *untypedTurns) remove(turn ports.TurnID) {
	u.mu.Lock()
	defer u.mu.Unlock()
	delete(u.ids, turn)
}

func (u *untypedTurns) recordLocked(ctx context.Context, q db.CoreConn, run ports.RunID) error {
	turn, err := db.InFlightTurn(ctx, q, run)
	if err != nil || turn == nil {
		return err
	}
	if _, ok := u.ids[turn.ID]; !ok {
		return nil
	}
	_, err = q.ExecContext(ctx, "UPDATE turns SET delivery='failed' WHERE id=? AND status='in_flight' AND delivery='pending'", turn.ID)
	return err
}
