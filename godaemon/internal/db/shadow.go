package db

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/schemaguard"

	"modernc.org/sqlite"
)

const shadowDriverName = "agm-sqlite-shadow"

var shadowDriver = &sqlite.Driver{}

var shadowHandles sync.Map

func init() {
	shadowDriver.RegisterConnectionHook(func(conn sqlite.ExecQuerierContext, _ string) error {
		r, ok := conn.(sqlite.AuthorizerRegisterer)
		if !ok {
			return errors.New("sqlite 連線不支援 authorizer，拒絕開 shadow 寫池")
		}
		return r.RegisterAuthorizer(authorizeShadow)
	})
	sql.Register(shadowDriverName, shadowDriver)
}

func authorizeShadow(action sqlite.AuthorizerActionCode, arg1, arg2, _, _ string) sqlite.AuthorizerReturnCode {
	return authorizeWith(nil, action, arg1, arg2)
}

func OpenShadowRW(shadowPath, liveDataDir string) (*sql.DB, error) {
	resolved, err := resolveShadowPath(shadowPath, liveDataDir)
	if err != nil {
		return nil, err
	}
	dsn, err := RWDSN(resolved)
	if err != nil {
		return nil, err
	}
	conn, err := sql.Open(shadowDriverName, dsn)
	if err != nil {
		return nil, fmt.Errorf("開啟 shadow 寫入資料庫：%w", err)
	}
	conn.SetMaxOpenConns(maxWriteConns)
	ctx, cancel := context.WithTimeout(context.Background(), openTimeout)
	defer cancel()
	if err := conn.PingContext(ctx); err != nil {
		conn.Close()
		return nil, fmt.Errorf("連線 shadow 寫入資料庫 %s：%w", resolved, err)
	}
	if err := schemaguard.Check(ctx, conn); err != nil {
		conn.Close()
		return nil, fmt.Errorf("schema 守門未通過 shadow %s：%w", resolved, err)
	}
	shadowHandles.Store(conn, struct{}{})
	return conn, nil
}

func IsShadow(conn *sql.DB) bool {
	_, ok := shadowHandles.Load(conn)
	return ok
}

func resolveShadowPath(shadowPath, liveDataDir string) (string, error) {
	if !filepath.IsAbs(shadowPath) {
		return "", fmt.Errorf("shadow 資料庫路徑必須是絕對路徑：%s", shadowPath)
	}
	resolved, err := filepath.EvalSymlinks(shadowPath)
	if err != nil {
		return "", fmt.Errorf("shadow 資料庫不存在或無法解析：%w", err)
	}
	info, err := os.Stat(resolved)
	if err != nil {
		return "", fmt.Errorf("shadow 資料庫不存在或無法解析：%w", err)
	}
	if !info.Mode().IsRegular() {
		return "", fmt.Errorf("shadow 資料庫必須是一般檔案：%s", resolved)
	}
	tmp, err := filepath.EvalSymlinks(os.TempDir())
	if err != nil {
		return "", fmt.Errorf("解析暫存目錄：%w", err)
	}
	if !pathWithin(resolved, tmp) {
		return "", fmt.Errorf("shadow 資料庫必須位於暫存目錄 %s 之下，拒絕：%s", tmp, resolved)
	}
	live, err := filepath.Abs(liveDataDir)
	if err != nil {
		return "", fmt.Errorf("解析正式資料目錄：%w", err)
	}
	if resolvedLive, err := filepath.EvalSymlinks(live); err == nil {
		live = resolvedLive
	}
	if pathWithin(resolved, live) {
		return "", fmt.Errorf("shadow 資料庫不得位於正式資料目錄 %s 之內：%s", live, resolved)
	}
	if liveInfo, err := os.Stat(Path(live)); err == nil && os.SameFile(liveInfo, info) {
		return "", fmt.Errorf("shadow 資料庫與正式資料庫是同一個檔案（硬連結）：%s", resolved)
	}
	return resolved, nil
}

func pathWithin(p, root string) bool {
	rel, err := filepath.Rel(root, p)
	if err != nil || filepath.IsAbs(rel) {
		return false
	}
	return rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}
