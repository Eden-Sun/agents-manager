package db

import (
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/appdir"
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
	ctx, cancel := openContext()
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

func AdoptShadowRW(dataDir string, conn *sql.DB) (func(), error) {
	if !IsShadow(conn) {
		return nil, errors.New("只收 OpenShadowRW 開的 shadow 寫池")
	}
	sharedRW.Lock()
	defer sharedRW.Unlock()
	key := dirKey(dataDir)
	if sharedRW.byDir[key] != nil {
		return nil, fmt.Errorf("資料目錄 %s 已經有共用寫池", dataDir)
	}
	if sharedRW.byDir == nil {
		sharedRW.byDir = map[string]*sql.DB{}
	}
	sharedRW.byDir[key] = conn
	return func() {
		sharedRW.Lock()
		defer sharedRW.Unlock()
		if sharedRW.byDir[key] == conn {
			delete(sharedRW.byDir, key)
		}
	}, nil
}

func resolveShadowPath(shadowPath, liveDataDir string) (string, error) {
	if shadowPath == "" || !filepath.IsAbs(shadowPath) {
		return "", fmt.Errorf("shadow 資料庫路徑必須是非空絕對路徑：%q", shadowPath)
	}
	if liveDataDir == "" || !filepath.IsAbs(liveDataDir) {
		return "", fmt.Errorf("正式資料目錄必須是非空絕對路徑：%q", liveDataDir)
	}
	tmp, err := shadowTempRoot()
	if err != nil {
		return "", err
	}
	liveDir, err := filepath.EvalSymlinks(filepath.Clean(liveDataDir))
	if err != nil {
		return "", fmt.Errorf("解析正式資料目錄 %s：%w", liveDataDir, err)
	}
	liveInfo, err := os.Stat(Path(liveDir))
	if err != nil {
		return "", fmt.Errorf("正式資料庫 stat 失敗，拒絕開 shadow：%w", err)
	}
	resolved, err := filepath.EvalSymlinks(shadowPath)
	if err != nil {
		return "", fmt.Errorf("shadow 資料庫不存在或無法解析：%w", err)
	}
	if strings.ContainsAny(resolved, "?#%") {
		return "", fmt.Errorf("shadow 路徑含 ?、# 或 %%（file: URI 會解碼），拒絕：%s", resolved)
	}
	info, err := os.Stat(resolved)
	if err != nil {
		return "", fmt.Errorf("shadow 資料庫不存在或無法解析：%w", err)
	}
	if !info.Mode().IsRegular() {
		return "", fmt.Errorf("shadow 資料庫必須是一般檔案：%s", resolved)
	}
	if nlinkOf(resolved, info) != 1 {
		return "", fmt.Errorf("shadow 資料庫有多個硬連結（Nlink≠1），拒絕：%s", resolved)
	}
	if !pathWithin(resolved, tmp) {
		return "", fmt.Errorf("shadow 資料庫必須位於暫存目錄 %s 之下，拒絕：%s", tmp, resolved)
	}
	if pathWithin(resolved, liveDir) {
		return "", fmt.Errorf("shadow 資料庫不得位於正式資料目錄 %s 之內：%s", liveDir, resolved)
	}
	for _, dd := range defaultDataDirs() {
		if pathWithin(resolved, dd) {
			return "", fmt.Errorf("shadow 資料庫不得位於 daemon 預設資料目錄 %s 之內：%s", dd, resolved)
		}
	}
	if os.SameFile(liveInfo, info) {
		return "", fmt.Errorf("shadow 資料庫與正式資料庫是同一個檔案：%s", resolved)
	}
	for _, suffix := range []string{"-wal", "-shm", "-journal"} {
		side := resolved + suffix
		fi, err := os.Lstat(side)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return "", fmt.Errorf("讀 shadow 旁檔 %s：%w", side, err)
		}
		if fi.Mode()&fs.ModeSymlink != 0 || nlinkOf(side, fi) != 1 {
			return "", fmt.Errorf("shadow 旁檔是符號連結或有多個硬連結，拒絕：%s", side)
		}
	}
	return resolved, nil
}

func shadowTempRoot() (string, error) {
	tmp, err := filepath.EvalSymlinks(os.TempDir())
	if err != nil {
		return "", fmt.Errorf("解析暫存目錄：%w", err)
	}
	if tmp == string(filepath.Separator) {
		return "", errors.New("暫存根是 /，拒絕開 shadow")
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("讀不到 $HOME，無法確認暫存根不含家目錄：%w", err)
	}
	if h, err := filepath.EvalSymlinks(home); err == nil {
		home = h
	}
	if pathWithin(home, tmp) {
		return "", fmt.Errorf("暫存根 %s 涵蓋 $HOME（%s），拒絕開 shadow", tmp, home)
	}
	return tmp, nil
}

func defaultDataDirs() []string {
	var raw []string
	if d := os.Getenv("AM_DATA_DIR"); d != "" {
		raw = append(raw, d)
	}
	if dir, err := appdir.Dir(); err == nil {
		raw = append(raw, dir)
	}
	out := make([]string, 0, len(raw))
	for _, d := range raw {
		abs, err := filepath.Abs(d)
		if err != nil {
			continue
		}
		if r, err := filepath.EvalSymlinks(abs); err == nil {
			abs = r
		}
		out = append(out, abs)
	}
	return out
}

func pathWithin(p, root string) bool {
	rel, err := filepath.Rel(root, p)
	if err != nil || filepath.IsAbs(rel) {
		return false
	}
	return rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}
