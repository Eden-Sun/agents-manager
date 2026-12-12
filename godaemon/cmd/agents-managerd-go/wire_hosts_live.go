package main

import (
	"context"
	"runtime"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/extaccess"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

const externalRefreshLoopName = "external-access-refresh"

func (c *core) startExternalAccess(ctx context.Context, store *config.Store, external *extaccess.Access) error {
	if c.rt.Mode != ports.ModeLive {
		external.Start(ctx, false)
		return nil
	}
	desired, err := extaccess.InitializeConfig(ctx, store, c.opts.existingInstall, runtime.GOOS == "windows", c.opts.exe)
	if err != nil {
		return err
	}
	external.Start(ctx, desired)
	return nil
}

func (c *core) wireExternalRefresh(external *extaccess.Access) {
	if c.rt.Mode == ports.ModeLive {
		c.loops = append(c.loops, loop{name: externalRefreshLoopName, restartable: true, run: external.RefreshLoop})
	}
}
