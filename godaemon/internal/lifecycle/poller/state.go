package poller

import (
	"context"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

type StoreState struct {
	Store *db.CoreStore
}

var _ State = StoreState{}

func (s StoreState) InFlightTurn(ctx context.Context, run ports.RunID) (*db.Turn, error) {
	var turn *db.Turn
	err := s.Store.Read(func(q db.CoreConn) (err error) {
		turn, err = db.InFlightTurn(ctx, q, run)
		return err
	})
	return turn, err
}

func (s StoreState) Run(ctx context.Context, run ports.RunID) (*db.Run, error) {
	var out *db.Run
	err := s.Store.Read(func(q db.CoreConn) (err error) {
		out, err = db.Fetch[db.Run](ctx, q, run)
		return err
	})
	return out, err
}

func (s StoreState) Bot(ctx context.Context, bot ports.BotID) (*db.Bot, error) {
	var out *db.Bot
	err := s.Store.Read(func(q db.CoreConn) (err error) {
		out, err = db.Fetch[db.Bot](ctx, q, bot)
		return err
	})
	return out, err
}

func (s StoreState) EchoTexts(ctx context.Context, turn ports.TurnID) ([]string, error) {
	return TurnEchoTexts(ctx, s.Store, turn)
}
