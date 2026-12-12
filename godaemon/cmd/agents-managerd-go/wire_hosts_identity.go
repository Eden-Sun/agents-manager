package main

import (
	"context"
	"log/slog"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/api/hostidentity"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/runners/identitysync"
)

type hostIdentitiesWiring struct {
	sync *identitysync.Service
}

func wireHostIdentities(c *core) error {
	h := &c.hosts
	emit := func(ctx context.Context, kind string, payload map[string]any) { c.hostEmit(ctx, kind, payload) }
	svc, err := identitysync.New(identitysync.Deps{
		Config: h.cfg, Projection: h.project, Hosts: h.auth, Exec: c.rt.HostExec, Tools: h.tools,
		ForgetModels: c.run.modelsCache.ForgetIdentity, Emit: emit, HostChanged: h.changes.HostChanged, SpawnDetect: h.conns.loops.Detect,
	})
	if err != nil {
		return err
	}
	c.hostIDs.sync = svc
	if c.run.quotaStore == nil {
		return nil
	}
	if err := hostidentity.Configure(hostidentity.Runtime{
		Store: c.store, Config: h.cfg, Projection: h.project, Hosts: h.auth, Exec: c.rt.HostExec, Tools: h.tools, Quotas: c.run.quotaStore,
		ForgetModels: c.run.modelsCache.ForgetIdentity, FleetOperators: c.fleetOperators, Emit: emit, SpawnDetect: h.conns.loops.Detect, Sync: svc,
	}); err != nil {
		return err
	}
	c.onShutdown = append(c.onShutdown, hostidentity.Reset)
	return nil
}

func (c *core) fleetOperators(ctx context.Context) []string {
	if c.rt.ConfigReader == nil {
		return nil
	}
	agents, err := c.rt.ConfigReader.AgentsFresh(ctx)
	if err != nil {
		slog.Warn("fleet operators unreadable; treating the list as empty", "error", err)
		return nil
	}
	return agents.FleetOperators
}
