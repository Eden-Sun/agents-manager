package main

import (
	"context"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
)

type apiUsageConfig struct{ c *core }

func (a apiUsageConfig) Get() (config.Config, error) {
	return apibotSources{c: a.c}.config(context.Background())
}
