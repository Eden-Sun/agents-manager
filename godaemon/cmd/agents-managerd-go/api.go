package main

import (
	"log/slog"
	"net/http"
	"path/filepath"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/auth"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps"
)

func initAPI(dataDir string, upstream http.Handler) error {
	token, err := auth.NewFileToken(filepath.Join(dataDir, "ui-token"))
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
		ServiceTokens:  auth.ServiceTokenSources(dataDir, "daemon-swap", "herdr-upgrade"),
		FleetOperators: cfg.Agents.FleetOperators,
		Upstream:       upstream,
	})
	return nil
}

func initEmitter(upstream, secret string) {
	e, err := deps.NewEmitter(upstream, secret)
	if err != nil {
		slog.Warn("WS emit 未啟用，會推事件的寫入路由轉給 Rust", "error", err)
	}
	deps.SetEmitter(e)
}
