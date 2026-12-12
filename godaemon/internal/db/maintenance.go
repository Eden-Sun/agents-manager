package db

import (
	"database/sql"
	"fmt"
	"os"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/schemaguard"
)

const maintenanceMaxConns = 1

func MaintenanceDSN(path string) (string, error) {
	if err := checkDSNPath(path); err != nil {
		return "", err
	}
	return "file:" + path +
		"?mode=rw" +
		"&_pragma=busy_timeout(10000)" +
		"&_pragma=journal_mode(WAL)", nil
}

func OpenMaintenance(dataDir string) (*sql.DB, error) {
	path := Path(dataDir)
	if _, err := os.Stat(path); err != nil {
		return nil, fmt.Errorf("開啟維護資料庫：%w", err)
	}
	dsn, err := MaintenanceDSN(path)
	if err != nil {
		return nil, err
	}
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, fmt.Errorf("開啟維護資料庫：%w", err)
	}
	db.SetMaxOpenConns(maintenanceMaxConns)
	ctx, cancel := openContext()
	defer cancel()
	if err := db.PingContext(ctx); err != nil {
		db.Close()
		return nil, fmt.Errorf("連線維護資料庫 %s：%w", path, err)
	}
	if err := schemaguard.Check(ctx, db); err != nil {
		db.Close()
		return nil, fmt.Errorf("schema 守門未通過 %s：%w", path, err)
	}
	return db, nil
}
