package db

import (
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"syscall"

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
	lock, err := os.OpenFile(filepath.Join(dataDir, "daemon.lock"), os.O_CREATE|os.O_RDWR|syscall.O_NOFOLLOW, 0600)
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
	info, err := lock.Stat()
	if err != nil {
		return nil, nil, nil, err
	}
	if !info.Mode().IsRegular() || info.Sys().(*syscall.Stat_t).Nlink != 1 {
		return nil, nil, nil, errors.New("invalid daemon.lock")
	}
	if err = syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		return nil, nil, nil, fmt.Errorf("daemon.lock: another daemon may be running: %w", err)
	}
	if err = lock.Truncate(0); err != nil {
		return nil, nil, nil, err
	}
	if _, err = fmt.Fprintf(lock, "pid %d\n", os.Getpid()); err != nil {
		return nil, nil, nil, err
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
	conn.SetMaxOpenConns(maxWriteConns)
	ctx, cancel := openContext()
	defer cancel()
	if err = schemaguard.Check(ctx, conn); err != nil {
		return nil, nil, nil, fmt.Errorf("live schema: %w", err)
	}
	ok = true
	return conn, &CoreStore{conn: conn}, func() { CloseSharedRW(dataDir); conn.Close(); lock.Close() }, nil
}
