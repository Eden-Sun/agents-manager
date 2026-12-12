package main

import (
	"context"
	"log/slog"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

func (c *core) refreshHerdrVersionOnEstablish(ctx context.Context, host string) {
	if c.rt.Mode != ports.ModeLive {
		slog.Debug("herdr version refresh skipped: replay mode has no herdr connection", "host", host)
		return
	}
	c.refreshHerdrVersion(ctx, host)
}
