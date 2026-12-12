package main

import apibuildslots "github.com/Eden-Sun/agents-manager/godaemon/internal/api/buildslots"

func (c *core) serveBuildSlots() {
	apibuildslots.SetLiveStore(c.store)
	c.onShutdown = append(c.onShutdown, func() { apibuildslots.SetLiveStore(nil) })
}
