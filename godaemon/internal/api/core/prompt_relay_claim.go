package core

import (
	"context"
	"errors"
	"net/http"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/relayauth"
)

func refuseUserRelay(ctx context.Context, s *db.CoreStore, target string, claimed *string) error {
	from, err := relayauth.Authenticate(ctx, s, http.Header{}, claimed, target)
	if err == nil && from != nil {
		return up(errors.New("relay_from was accepted without a bot token"))
	}
	return err
}
