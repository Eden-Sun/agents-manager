package main

import (
	"net/http"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/auth"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps"
)

func initAPI(dataDir string, upstream http.Handler) error {
	token, err := auth.LoadUIToken(dataDir)
	if err != nil {
		return err
	}
	ro, err := db.Open(dataDir)
	if err != nil {
		return err
	}
	cfg, err := config.Load(dataDir)
	if err != nil {
		return err
	}
	deps.Configure(deps.Deps{
		DB:             ro,
		DataDir:        dataDir,
		UIToken:        token,
		ServiceTokens:  auth.LoadServiceTokens(dataDir, "daemon-swap", "herdr-upgrade"),
		FleetOperators: cfg.Agents.FleetOperators,
		Upstream:       upstream,
	})
	return nil
}
