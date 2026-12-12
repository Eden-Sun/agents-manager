package main

import (
	"context"
	"fmt"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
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
