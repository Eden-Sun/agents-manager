package main

import (
	"context"
	"database/sql"
	"log/slog"
	"net/http"
	"path/filepath"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/auth"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/localfs"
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
	reader, err := config.OpenReaderFromDataDir(context.Background(), dataDir, localfs.New())
	if err != nil {
		return err
	}
	fleet := func(ctx context.Context) []string {
		agents, err := reader.AgentsFresh(ctx)
		if err != nil {
			slog.Warn("fleet operators unreadable; treating the list as empty", "error", err)
			return nil
		}
		return agents.FleetOperators
	}
	var live *db.Watched
	live = db.OpenWatched(dataDir, func(pool *sql.DB) { deps.FollowPool(live, pool) })
	deps.Configure(deps.Deps{
		DB:             live.Pool(),
		DataDir:        dataDir,
		UIToken:        token,
		ServiceTokens:  auth.ServiceTokenSources(dataDir, serviceTokenIDs...),
		FleetOperators: fleet,
		Upstream:       upstream,
		Gate:           live,
	})
	deps.SetChildAuthenticator(formalChildAuth{db: live, agents: formalChildAgents{dataDir: dataDir}})
	return nil
}

func initEmitter(upstream, secret string) {
	e, err := deps.NewEmitter(upstream, secret)
	if err != nil {
		slog.Warn("WS emit 未啟用，會推事件的寫入路由轉給 Rust", "error", err)
	}
	deps.SetEmitter(e)
}
