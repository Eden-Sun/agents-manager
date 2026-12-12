package db

import (
	"database/sql"
	"fmt"
	"os"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/schemaguard"
)

func prepareLiveDB(dataDir string) error {
	path := Path(dataDir)
	if err := checkDSNPath(path); err != nil {
		return err
	}
	ctx, cancel := openContext()
	defer cancel()
	info, err := os.Lstat(path)
	if os.IsNotExist(err) {
		f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_RDWR, 0600)
		if err != nil {
			return err
		}
		if err := f.Close(); err != nil {
			return err
		}
	} else if err != nil {
		return err
	} else if !info.Mode().IsRegular() {
		return fmt.Errorf("expected regular database in %s", dataDir)
	}
	db, err := sql.Open("sqlite", "file:"+path+"?mode=rw&_pragma=busy_timeout(10000)&_pragma=foreign_keys(1)&_txlock=immediate")
	if err != nil {
		return err
	}
	defer db.Close()
	db.SetMaxOpenConns(maxWriteConns)
	var version int64
	if err := db.QueryRowContext(ctx, "PRAGMA user_version").Scan(&version); err != nil {
		return err
	}
	switch {
	case version > schemaguard.PinnedVersion:
		return fmt.Errorf("資料庫 schema %d 比支援的 %d 新，請先升級 daemon", version, schemaguard.PinnedVersion)
	case version == schemaguard.PinnedVersion:
		return nil
	case version != 0 || (info != nil && info.Size() != 0):
		return fmt.Errorf("資料庫 schema %d 過舊，請先用 Rust 版升級到 %d", version, schemaguard.PinnedVersion)
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := schemaguard.CreateFresh(ctx, tx); err != nil {
		return err
	}
	return tx.Commit()
}
