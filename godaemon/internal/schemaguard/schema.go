package schemaguard

import (
	"context"
	"database/sql"
	_ "embed"
	"fmt"
	"strings"
	"sync"

	_ "modernc.org/sqlite"
)

//go:generate go run gen_pinned.go ../../../crates/am-base/src/db.rs

//go:embed fresh.sql
var freshSQL string

var expectedOnce = sync.OnceValues(func() ([]Object, error) {
	return buildExpected(context.Background())
})

func Expected() ([]Object, error) {
	return expectedOnce()
}

func buildExpected(ctx context.Context) ([]Object, error) {
	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		return nil, err
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	if _, err := db.ExecContext(ctx, freshSQL); err != nil {
		return nil, fmt.Errorf("載入 fresh.sql（schema 的標準答案）：%w", err)
	}
	return ReadObjects(ctx, db)
}

func Check(ctx context.Context, db *sql.DB) error {
	var version int64
	if err := db.QueryRowContext(ctx, "PRAGMA user_version").Scan(&version); err != nil {
		return fmt.Errorf("讀 user_version: %w", err)
	}
	if version != PinnedVersion {
		return fmt.Errorf("資料庫的 schema 版本是 %d，這顆 Go daemon 認得的是 %d。Go 版不跑 migrate：請先用 Rust daemon 把它升到 %d。", version, PinnedVersion, PinnedVersion)
	}
	want, err := Expected()
	if err != nil {
		return err
	}
	have, err := ReadObjects(ctx, db)
	if err != nil {
		return err
	}
	if problems := Drift(want, have); len(problems) > 0 {
		return fmt.Errorf("schema drift：\n%s", strings.Join(problems, "\n"))
	}
	return nil
}
