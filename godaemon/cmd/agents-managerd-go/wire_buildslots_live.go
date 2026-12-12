package main

import (
	apibuildslots "github.com/Eden-Sun/agents-manager/godaemon/internal/api/buildslots"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

func (c *core) wireBuildSlotsLive() {
	if c.rt.Mode != ports.ModeLive {
		return
	}
	apibuildslots.UseLiveStore(c.store)
	c.onShutdown = append(c.onShutdown, apibuildslots.ResetLiveStore)
}
