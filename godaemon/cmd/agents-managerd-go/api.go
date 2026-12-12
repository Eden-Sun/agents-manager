package main

import (
	"database/sql"
	"log/slog"
	"net/http"
	"path/filepath"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/auth"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps"
)

var serviceTokenIDs = []string{"daemon-swap", "herdr-upgrade"}

func initAPI(dataDir string, upstream http.Handler) error {
	if err := deps.CheckReadRoutes(); err != nil {
		return err
	}
	token, err := auth.NewFileToken(filepath.Join(dataDir, "ui-token"))
	if err != nil {
		return err
	}
	cfg, err := config.Load(dataDir)
	if err != nil {
		return err
	}
	var live *db.Watched
	live = db.OpenWatched(dataDir, func(pool *sql.DB) { deps.FollowPool(live, pool) })
	deps.Configure(deps.Deps{
		DB:             live.Pool(),
		DataDir:        dataDir,
		UIToken:        token,
		ServiceTokens:  auth.ServiceTokenSources(dataDir, serviceTokenIDs...),
		FleetOperators: cfg.Agents.FleetOperators,
		Upstream:       upstream,
		Gate:           live,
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
