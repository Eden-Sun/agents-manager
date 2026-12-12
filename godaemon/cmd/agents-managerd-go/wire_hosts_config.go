package main

import (
	"context"
	"fmt"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/extaccess"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

func (c *core) openConfigStore(ctx context.Context) (*config.Store, error) {
	if c.rt.Mode == ports.ModeLive {
		dir := c.opts.dataDir
		if dir == "" && c.rt.RuntimeMeta != nil {
			dir = c.rt.RuntimeMeta.DataDir()
		}
		return config.OpenLiveStore(ctx, config.PathIn(dir), c.rt.LocalFS)
	}
	path, err := shadowConfigPath(c)
	if err != nil {
		return nil, fmt.Errorf("shadow config: %w", err)
	}
	return config.OpenShadowStore(ctx, path, c.rt.LocalFS)
}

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
