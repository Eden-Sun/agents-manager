package main

import (
	"net/http"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/api/env"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/auth"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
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
	env.Init(env.State{DB: ro, DataDir: dataDir, UIToken: token, Upstream: upstream})
	return nil
}
