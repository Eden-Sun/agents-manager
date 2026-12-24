package main

import ()

func (c *core) spawnPermitGap() string {
	switch {
	case c.run.reconcile.scan == nil:
		return "reconcile.PaneScan.NotePurpose"
	case c.relayPreflight() == nil:
		return "start.Preflight.Pretrust"
	case c.run.modelsRefresh == nil:
		return "models-refresh"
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
