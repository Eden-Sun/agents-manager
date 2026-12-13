package schemaguard

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"time"
)

const (
	BaseVersion     int64  = 124
	BaseFingerprint string = "9521558589b200d2"
)

type Migration struct {
	Version       int64
	Fingerprint   string
	NoForeignKeys bool
	Up            func(ctx context.Context, tx *sql.Tx) error
}

var Migrations = []Migration{
	{Version: 125, Fingerprint: "b0c242674140928b", NoForeignKeys: true, Up: migrate125BotsKind},
}

var ErrTooOld = errors.New("資料庫 schema 比 Go 能升級的最低版本還舊")

var ErrTooNew = errors.New("資料庫 schema 比這顆 daemon 新")

func History() []Pin {
	pins := []Pin{{Version: BaseVersion, Fingerprint: BaseFingerprint}}
	for _, m := range Migrations {
		pins = append(pins, Pin{Version: m.Version, Fingerprint: m.Fingerprint})
	}
	return pins
}

type MigrateResult struct {
	From, To int64
	Backup   string
}

func Migrate(ctx context.Context, db *sql.DB, path string) (MigrateResult, error) {
	return migrateWith(ctx, db, path, BaseVersion, Migrations)
}

func migrateWith(ctx context.Context, db *sql.DB, path string, base int64, steps []Migration) (MigrateResult, error) {
	target := base
	for i, m := range steps {
		if m.Version != base+int64(i)+1 || m.Up == nil {
			return MigrateResult{}, fmt.Errorf("migration 清單要從 %d 起逐版往上、每版都有 Up：第 %d 項是 %d", base+1, i+1, m.Version)
		}
		target = m.Version
	}
	conn, err := db.Conn(ctx)
	if err != nil {
		return MigrateResult{}, err
	}
	defer conn.Close()
	version, err := userVersion(ctx, conn)
	if err != nil {
		return MigrateResult{}, err
	}
	res := MigrateResult{From: version, To: version}
	switch {
	case version > target:
		return res, fmt.Errorf("%w：資料庫是 %d，這顆 daemon 認得到 %d，請換新版 daemon", ErrTooNew, version, target)
	case version == target:
		return res, nil
	case version < base:
		return res, fmt.Errorf("%w：資料庫是 %d，Go 只能從 %d 往上升，請先用 rust-legacy 升到 %d", ErrTooOld, version, base, base)
	}
	if path != "" {
		backup, err := backupBeforeMigrate(ctx, conn, path, version)
		if err != nil {
			return res, fmt.Errorf("升級前備份：%w", err)
		}
		res.Backup = backup
	}
	for _, m := range steps[version-base:] {
		if err := applyMigration(ctx, conn, m); err != nil {
			return res, fmt.Errorf("schema 升到 %d：%w", m.Version, err)
		}
		res.To = m.Version
	}
	return res, nil
}

func userVersion(ctx context.Context, conn *sql.Conn) (int64, error) {
	var v int64
	if err := conn.QueryRowContext(ctx, "PRAGMA user_version").Scan(&v); err != nil {
		return 0, fmt.Errorf("讀 user_version：%w", err)
	}
	return v, nil
}

func backupBeforeMigrate(ctx context.Context, conn *sql.Conn, path string, version int64) (string, error) {
	backup := fmt.Sprintf("%s.v%d.bak", path, version)
	if _, err := os.Lstat(backup); err == nil {
		backup = fmt.Sprintf("%s.v%d.%s.bak", path, version, time.Now().UTC().Format("20060102T150405Z"))
	} else if !os.IsNotExist(err) {
		return "", err
	}
	if _, err := conn.ExecContext(ctx, "VACUUM INTO ?", backup); err != nil {
		return "", err
	}
	return backup, nil
}

func applyMigration(ctx context.Context, conn *sql.Conn, m Migration) (err error) {
	if m.NoForeignKeys {
		if _, err := conn.ExecContext(ctx, "PRAGMA foreign_keys = OFF"); err != nil {
			return err
		}
		defer func() {
			if _, ferr := conn.ExecContext(context.WithoutCancel(ctx), "PRAGMA foreign_keys = ON"); ferr != nil && err == nil {
				err = ferr
			}
		}()
	}
	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if err := m.Up(ctx, tx); err != nil {
		return err
	}
	if m.NoForeignKeys {
		if err := foreignKeysHold(ctx, tx); err != nil {
			return err
		}
	}
	if _, err := tx.ExecContext(ctx, fmt.Sprintf("PRAGMA user_version = %d", m.Version)); err != nil {
		return err
	}
	return tx.Commit()
}

func foreignKeysHold(ctx context.Context, tx *sql.Tx) error {
	rows, err := tx.QueryContext(ctx, "PRAGMA foreign_key_check")
	if err != nil {
		return err
	}
	defer rows.Close()
	if rows.Next() {
		var table string
		var rowid sql.NullInt64
		var parent string
		var fkid int64
		if err := rows.Scan(&table, &rowid, &parent, &fkid); err != nil {
			return err
		}
		return fmt.Errorf("升級後外鍵不成立：%s rowid %v 指向 %s", table, rowid.Int64, parent)
	}
	return rows.Err()
}
