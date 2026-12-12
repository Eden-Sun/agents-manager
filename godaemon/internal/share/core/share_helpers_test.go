package core

import (
	"context"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
)

func enableShare(ctx context.Context, s *db.CoreStore, botID string) (*string, error) {
	out, err := SetShareEnabled(ctx, s, botID, nil)
	return out.Token, err
}

func setAllowEmbed(ctx context.Context, s *db.CoreStore, botID string, allow bool) (bool, error) {
	_, err := SetShareEnabled(ctx, s, botID, &allow)
	return err == nil, err
}
