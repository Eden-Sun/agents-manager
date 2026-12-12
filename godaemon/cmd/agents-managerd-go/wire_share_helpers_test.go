package main

import (
	"context"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	sharecore "github.com/Eden-Sun/agents-manager/godaemon/internal/share/core"
)

func enableShare(ctx context.Context, s *db.CoreStore, botID string) (*string, error) {
	out, err := sharecore.SetShareEnabled(ctx, s, botID, nil)
	return out.Token, err
}

func setAllowEmbed(ctx context.Context, s *db.CoreStore, botID string, allow bool) (bool, error) {
	_, err := sharecore.SetShareEnabled(ctx, s, botID, &allow)
	return err == nil, err
}
