package c1

import (
	"database/sql"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
)

func openRO(dir string) (*sql.DB, error) {
	return db.Open(dir)
}
