package main

import (
	"context"
	"log/slog"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/runners/identitykind"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/tools"
)

func wireHostIdentityKinds(c *core) (err error) {
	c.hostSvc.identityKinds, err = identitykind.New(identitykind.Deps{
		Store: c.store, Identities: c.detectedIdentities, Emit: c.hostEmit,
		Quotas: func() identitykind.Quotas {
			if quotas := c.run.quotaStore; quotas != nil {
				return quotas
			}
			return nil
		},
	})
	return err
}

func (c *core) detectedIdentities(_ context.Context, host string) ([]tools.Identity, bool) {
	ht, known := c.hosts.tools.Snapshot(host)
	if !known {
		return nil, false
	}
	cfg, err := c.hosts.cfg.Get()
	if err != nil {
		slog.Warn("settings unreadable; identities of another kind are left alone", "host", host, "error", err)
		return nil, false
	}
	return tools.IdentitiesForHost(cfg.Identities, host, ht.ShellIdentities, true), true
}
