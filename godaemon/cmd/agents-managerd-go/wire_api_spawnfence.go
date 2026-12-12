package main

import (
	"github.com/Eden-Sun/agents-manager/godaemon/internal/api/botops"
	apicore "github.com/Eden-Sun/agents-manager/godaemon/internal/api/core"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps"
)

func (c *core) spawnPermitGap() string {
	switch {
	case c.run.reconcile.scan == nil:
		return "reconcile.PaneScan.NotePurpose"
	case c.relayPreflight() == nil:
		return "start.Preflight.Pretrust"
	case c.run.modelsRefresh == nil:
		return "models-refresh"
	case !deps.P2GroupEnabled(apicore.Group) || !deps.P2GroupEnabled(botops.Group):
		return "spawn permits and credential rotation must share one process: groups " + apicore.Group + " and " + botops.Group
	}
	if err := c.botOpsLifecycleGate(); err != nil {
		return "bots/{id}/credential/rotate: " + err.Error()
	}
	return ""
}

func (c *core) botOpsRotateGate() error {
	d := c.api.relay.deps
	if d == nil {
		return apiPortMissing("relay.Deps")
	}
	if problem := d.RouteProblem(); problem != "" {
		return apiPortMissing("relay.Deps: " + problem)
	}
	if gap := c.spawnPermitGap(); gap != "" {
		return apiPortMissing("relay/spawn: " + gap)
	}
	return nil
}
