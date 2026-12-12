package core

import (
	"context"
	"errors"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisor/responder"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisor/store"
)

type storeBots struct{ s *db.CoreStore }

func (b storeBots) BotByID(ctx context.Context, id string) (rec responder.BotRecord, ok bool, err error) {
	err = b.s.Read(func(q db.CoreConn) (err error) {
		rec, ok, err = store.LookupBot(ctx, q, id)
		return err
	})
	return rec, ok, err
}

func botName(ctx context.Context, s *db.CoreStore, id string) (string, error) {
	rec, _, err := storeBots{s}.BotByID(ctx, id)
	return rec.Name, err
}

func refuseUserRelay(ctx context.Context, s *db.CoreStore, target string, claimed *string) error {
	from, err := responder.Authenticate(ctx, storeBots{s}, responder.RelayClaims{Claimed: claimed, Target: target})
	if err == nil && from != nil {
		return up(errors.New("relay_from was accepted without a bot token"))
	}
	return err
}
