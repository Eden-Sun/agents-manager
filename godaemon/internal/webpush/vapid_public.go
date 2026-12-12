package webpush

import (
	"context"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

func PublicKeyFor(ctx context.Context, lfs ports.LocalFS, dir string) (string, error) {
	sk, err := loadOrCreateKey(ctx, lfs, dir)
	if err != nil {
		return "", err
	}
	return PublicKeyB64(sk)
}
