package main

import (
	"context"

	apicore "github.com/Eden-Sun/agents-manager/godaemon/internal/api/core"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
)

type apiUsageConfig struct{ src apibotSources }

func (a apiUsageConfig) Get() (config.Config, error) { return a.src.config(context.Background()) }

func apiUsagePorts(c *core) apicore.APIUsagePorts {
	out := apicore.APIUsagePorts{}
	if c.rt.RuntimeMeta != nil {
		out.Config = apiUsageConfig{apibotSources{c: c, peers: c.apibot.peers}}
	}
	if c.apibot.sweeper != nil {
		out.Stuck = c.apibot.sweeper
	}
	return out
}
