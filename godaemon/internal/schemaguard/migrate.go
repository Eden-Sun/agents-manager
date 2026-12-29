package schemaguard

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"time"
)

type Pin struct {
	Version     int64
	Fingerprint string
}

const (
	BaseVersion     int64  = 118
	BaseFingerprint string = "adbb72ff777a278e"
	lastRustVersion int64  = 122
)

type Migration struct {
	Version       int64
	Fingerprint   string
	NoForeignKeys bool
	Up            func(ctx context.Context, tx *sql.Tx) error
}

var Migrations = []Migration{
	{Version: 119, Fingerprint: "d99c2438b9dfe767", Up: migrate119RemotePurgesByHost},
	{Version: 120, Fingerprint: "f805ae37211356f8", Up: migrate120MessagesReplyQuote},
	{Version: 121, Fingerprint: "d548c9808d7531ed", Up: migrate121RelayOriginRequest},
	{Version: 122, Fingerprint: "36796fca992a8709", Up: migrate122AgyKickstarts},
	{Version: 123, Fingerprint: "f99c843d890fa4fa", Up: migrate123RunsAgySendNow},
	{Version: 124, Fingerprint: "9521558589b200d2", Up: migrate124BotsKind},
	{Version: 125, Fingerprint: "b0c242674140928b", NoForeignKeys: true, Up: migrate125BotsKind},
	{Version: 126, Fingerprint: "2c93a9189fd3264b", Up: migrate126RunsLaunchModel},
	{Version: 127, Fingerprint: "3c91bfdca9d10275", Up: migrate127HistoryIndexes},
	{Version: 128, Fingerprint: "7fae996fd8ed87a7", Up: migrate128SchedulesDayDone},
	{Version: threeQueuedVersion, Fingerprint: "973d237fb89c068e", Up: migrateThreeQueuedUserTurns},
	{Version: 130, Fingerprint: "a42bc553dc8a01cb", Up: migrate130QuotaSamples},
	{Version: 131, Fingerprint: "37c60c68dac73305", Up: migrate131ProjectsWorkMode},
	{Version: 132, Fingerprint: "ff0192fb5cbb64f8", Up: migrate132ProjectsWorkModeSince},
	{Version: 133, Fingerprint: "5210e1f91c721afd", Up: migrate133CodexSteersAttachmentsBound},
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
		return res, fmt.Errorf("%w：資料庫是 %d，Go 只能從 %d 往上升，請先備份，再用 v0.3.3 升到 %d", ErrTooOld, version, base, lastRustVersion)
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
	if res.Backup != "" {
		removed, err := PruneMigrationBackups(path, KeepMigrationBackups)
		if err != nil {
			slog.Warn("舊的 schema 升級備份沒刪乾淨，下次升級再試", "error", err)
		}
		if len(removed) > 0 {
			slog.Info("刪掉舊的 schema 升級備份", "removed", removed, "kept", KeepMigrationBackups)
		}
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
	f, err := os.OpenFile(backup, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return "", err
	}
	if err := f.Close(); err != nil {
		return "", err
	}
	if _, err := conn.ExecContext(ctx, "VACUUM INTO ?", backup); err != nil {
		_ = os.Remove(backup)
		return "", err
	}
	if err := verifyBackup(ctx, conn, backup, version); err != nil {
		return "", fmt.Errorf("備份 %s 驗證失敗：%w", backup, err)
	}
	return backup, nil
}

func verifyBackup(ctx context.Context, conn *sql.Conn, backup string, version int64) (err error) {
	if _, err := conn.ExecContext(ctx, "ATTACH DATABASE ? AS migrate_backup", "file:"+backup+"?mode=ro"); err != nil {
		return err
	}
	defer func() {
		if _, derr := conn.ExecContext(context.WithoutCancel(ctx), "DETACH DATABASE migrate_backup"); derr != nil && err == nil {
			err = derr
		}
	}()
	var got int64
	if err := conn.QueryRowContext(ctx, "PRAGMA migrate_backup.user_version").Scan(&got); err != nil {
		return err
	}
	if got != version {
		return fmt.Errorf("user_version 是 %d，應該是 %d", got, version)
	}
	var check string
	if err := conn.QueryRowContext(ctx, "PRAGMA migrate_backup.quick_check").Scan(&check); err != nil {
		return err
	}
	if check != "ok" {
		return fmt.Errorf("quick_check：%s", check)
	}
	return nil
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
	var fkBefore map[string]struct{}
	if m.NoForeignKeys {
		var err error
		fkBefore, err = fkViolationKeys(ctx, tx)
		if err != nil {
			return err
		}
		if len(fkBefore) > 0 {
			slog.Info("schema 升級前已存在的外鍵違規照原樣保留", "version", m.Version, "count", len(fkBefore))
		}
	}
	if err := m.Up(ctx, tx); err != nil {
		return err
	}
	if m.NoForeignKeys {
		if err := foreignKeysHold(ctx, tx, fkBefore); err != nil {
			return err
		}
	}
	if _, err := tx.ExecContext(ctx, fmt.Sprintf("PRAGMA user_version = %d", m.Version)); err != nil {
		return err
	}
	return tx.Commit()
}

type fkQuerier interface {
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

func fkViolationKeys(ctx context.Context, q fkQuerier) (map[string]struct{}, error) {
	rows, err := q.QueryContext(ctx, "PRAGMA foreign_key_check")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	type violation struct {
		table, parent string
		rowid         sql.NullInt64
		fkid          int64
	}
	var found []violation
	for rows.Next() {
		var v violation
		if err := rows.Scan(&v.table, &v.rowid, &v.parent, &v.fkid); err != nil {
			return nil, err
		}
		found = append(found, v)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	rows.Close()
	out := map[string]struct{}{}
	for _, v := range found {
		key := fmt.Sprintf("%s|%s|%d|", v.table, v.parent, v.fkid)
		if v.table == "bots" && v.rowid.Valid {
			var id string
			if err := q.QueryRowContext(ctx, "SELECT id FROM bots WHERE rowid = ?", v.rowid.Int64).Scan(&id); err == nil {
				key += "id:" + id
			} else {
				key += fmt.Sprintf("rowid:%d", v.rowid.Int64)
			}
		} else {
			key += fmt.Sprintf("rowid:%d", v.rowid.Int64)
		}
		out[key] = struct{}{}
	}
	return out, nil
}

func foreignKeysHold(ctx context.Context, tx *sql.Tx, before map[string]struct{}) error {
	after, err := fkViolationKeys(ctx, tx)
	if err != nil {
		return err
	}
	for key := range after {
		if _, ok := before[key]; !ok {
			return fmt.Errorf("升級後新增外鍵違規：%s", key)
		}
	}
	return nil
}
