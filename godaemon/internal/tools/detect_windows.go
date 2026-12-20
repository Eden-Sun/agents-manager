package tools

import (
	"context"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/winenv"
)

func init() {
	localProbe = func(ctx context.Context) (string, error) {
		return winenv.ProbeCtx(ctx), nil
	}
	localHerdrProbe = func(ctx context.Context) (string, error) {
		return winenv.ProbeHerdr(ctx), nil
	}
}
