package dboptimize

import (
	"database/sql"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
)

func OpenOwner(dataDir string) (*sql.DB, error) {
	return db.OpenRW(dataDir)
}
