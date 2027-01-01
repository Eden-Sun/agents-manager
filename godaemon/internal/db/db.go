package db

import (
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/schemaguard"

	_ "modernc.org/sqlite"
)

const FileName = "agents-manager.sqlite3"

const maxOpenConns = 8

const openTimeout = 10 * time.Second

func Path(dataDir string) string {
	return filepath.Join(dataDir, FileName)
}

func DSN(path string) (string, error) {
	if strings.ContainsAny(path, "?#%") {
		return "", fmt.Errorf("資料庫路徑含 ?、# 或 %%（file: URI 會解碼），無法組成 DSN：%s", path)
	}
	return "file:" + path +
		"?mode=ro" +
		"&_pragma=busy_timeout(10000)" +
		"&_pragma=foreign_keys(1)" +
		"&_pragma=synchronous(NORMAL)" +
		"&_pragma=journal_mode(WAL)" +
		"&_pragma=mmap_size(1073741824)" +
		"&_pragma=query_only(1)", nil
}

func Open(dataDir string) (*sql.DB, error) {
	path := Path(dataDir)
	if _, err := os.Stat(path); err != nil {
		return nil, fmt.Errorf("開啟唯讀資料庫：%w", err)
	}
	dsn, err := DSN(path)
	if err != nil {
		return nil, err
	}
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, fmt.Errorf("開啟唯讀資料庫：%w", err)
	}
	db.SetMaxOpenConns(maxOpenConns)
	ctx, cancel := openContext()
	defer cancel()
	if err := db.PingContext(ctx); err != nil {
		db.Close()
		return nil, fmt.Errorf("連線唯讀資料庫 %s：%w", path, err)
	}
	if err := schemaguard.Check(ctx, db); err != nil {
		db.Close()
		return nil, fmt.Errorf("schema 守門未通過 %s：%w", path, err)
	}
	return db, nil
}

func OpenReadOnlyPath(path string) (*sql.DB, error) {
	if _, err := os.Stat(path); err != nil {
		return nil, fmt.Errorf("open read-only db: %w", err)
	}
	dsn, err := DSN(path)
	if err != nil {
		return nil, err
	}
	conn, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, fmt.Errorf("open read-only db: %w", err)
	}
	conn.SetMaxOpenConns(maxOpenConns)
	ctx, cancel := openContext()
	defer cancel()
	if err := conn.PingContext(ctx); err != nil {
		conn.Close()
		return nil, fmt.Errorf("ping read-only db %s: %w", path, err)
	}
	return conn, nil
}
