package main

import (
	"context"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/runners/runaux"
)

type slotIdentities struct{ c *core }

func (a slotIdentities) Identities(ctx context.Context, host string) ([]runaux.NamedIdentity, error) {
	list, err := a.c.turboIdentities(ctx, host)
	if err != nil {
		return nil, err
	}
	out := make([]runaux.NamedIdentity, 0, len(list))
	for _, id := range list {
		out = append(out, runaux.NamedIdentity{Name: id.Name, Kind: id.Kind})
	}
	return out, nil
}

type slotZone struct{ c *core }

func (z slotZone) timeZone(ctx context.Context) string {
	if r := z.c.rt.ConfigReader; r != nil {
		if cfg, err := r.AgentsFresh(ctx); err == nil {
			return cfg.TimeZone()
		}
	}
	return ports.DefaultUserTimeZone
}
