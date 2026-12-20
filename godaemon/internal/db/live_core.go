package db

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/schemaguard"
	"modernc.org/sqlite"
)

const liveDriverName = "agm-sqlite-live"

func init() {
	driver := &sqlite.Driver{}
	driver.RegisterConnectionHook(func(conn sqlite.ExecQuerierContext, _ string) error {
		r, ok := conn.(sqlite.AuthorizerRegisterer)
		if !ok {
			return errors.New("live SQLite authorizer unavailable")
		}
		return r.RegisterAuthorizer(authorizeShadow)
	})
	sql.Register(liveDriverName, driver)
}

func OpenLiveCore(dataDir string) (*sql.DB, *CoreStore, func(), error) {
	if !filepath.IsAbs(dataDir) {
		return nil, nil, nil, errors.New("live data directory must be absolute")
	}
	lock, err := AcquireDaemonLock(dataDir)
	if err != nil {
		return nil, nil, nil, err
	}
	var conn *sql.DB
	ok := false
	defer func() {
		if !ok {
			if conn != nil {
				conn.Close()
			}
			lock.Close()
		}
	}()
	if err = lock.Truncate(0); err != nil {
		return nil, nil, nil, err
	}
	if _, err = fmt.Fprintf(lock, "pid %d\n", os.Getpid()); err != nil {
		return nil, nil, nil, err
	}
	sharedRW.Lock()
	defer sharedRW.Unlock()
	key := dirKey(dataDir)
	if sharedRW.byDir[key] != nil {
		return nil, nil, nil, fmt.Errorf("資料目錄 %s 已經有共用寫池", dataDir)
	}
	if err = prepareLiveDB(dataDir); err != nil {
		return nil, nil, nil, err
	}
	dsn, err := RWDSN(Path(dataDir))
	if err != nil {
		return nil, nil, nil, err
	}
	conn, err = sql.Open(liveDriverName, dsn)
	if err != nil {
		return nil, nil, nil, err
	}
	conn.SetMaxOpenConns(LiveMaxConns)
	unpaceLive(conn)
	ctx, cancel := openContext()
	defer cancel()
	if err = schemaguard.Check(ctx, conn); err != nil {
		return nil, nil, nil, fmt.Errorf("live schema: %w", err)
	}
	if err = backfillLive(context.Background(), conn); err != nil {
		return nil, nil, nil, fmt.Errorf("正式資料庫開機補資料：%w", err)
	}
	if sharedRW.byDir == nil {
		sharedRW.byDir = make(map[string]*sql.DB)
	}
	sharedRW.byDir[key] = conn
	ok = true
	var once sync.Once
	return conn, &CoreStore{conn: conn}, func() {
		once.Do(func() {
			sharedRW.Lock()
			if sharedRW.byDir[key] == conn {
				delete(sharedRW.byDir, key)
			}
			sharedRW.Unlock()
			closeLivePool(conn)
			lock.Close()
		})
	}, nil
}

func AcquireDaemonLock(dataDir string) (*os.File, error) {
	lock, err := openDaemonLock(filepath.Join(dataDir, "daemon.lock"))
	if err != nil {
		return nil, err
	}
	info, err := lock.Stat()
	if err == nil && (!info.Mode().IsRegular() || NlinkFile(lock, info) != 1) {
		err = errors.New("invalid daemon.lock")
	}
	if err == nil {
		if err = tryDaemonLock(lock); err != nil {
			err = fmt.Errorf("daemon.lock: another daemon may be running: %w", err)
		}
	}
	if err != nil {
		lock.Close()
		return nil, err
	}
	return lock, nil
}
