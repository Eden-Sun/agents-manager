package main

import (
	"database/sql"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
)

func openShadowPool(path, dataDir string) (*sql.DB, error) {
	return db.OpenShadowRW(path, dataDir)
}
