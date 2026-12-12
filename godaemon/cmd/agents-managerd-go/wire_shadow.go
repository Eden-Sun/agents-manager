package main

import (
	"database/sql"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/shadow"
)

func openShadowPool(path, dataDir string) (*sql.DB, error) {
	return db.OpenShadowRW(path, dataDir)
}

func shadowReplayPorts() (ports.HerdrPort, ports.JudgeLLM) {
	return shadow.NewReplayHerdr(nil, nil), shadow.NewReplayLLM()
}
