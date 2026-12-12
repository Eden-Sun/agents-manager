package main

import (
	"context"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/extaccess"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

func (c *core) liveExternalAccess(store *config.Store) bool {
	if c.rt.Mode != ports.ModeLive || store == nil {
		return false
	}
	cfg, err := store.Get()
	if err != nil {
		return false
	}
	return cfg.Server.ExternalAccess != nil && *cfg.Server.ExternalAccess
}

func (c *core) wireExternalRefreshLoop(external *extaccess.Access) {
	c.loops = append(c.loops, loop{
		name:        "external-access-refresh",
		restartable: true,
		run: func(ctx context.Context) {
			if c.rt.Mode == ports.ModeLive {
				external.RefreshLoop(ctx)
			}
		},
	})
}
