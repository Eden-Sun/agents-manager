package schemaguard

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
)

func migrate123RunsAgySendNow(ctx context.Context, tx *sql.Tx) error {
	var exists bool
	if err := tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM pragma_table_info('runs') WHERE name = 'agy_send_now')").Scan(&exists); err != nil || exists {
		return err
	}
	_, err := tx.ExecContext(ctx, "ALTER TABLE runs ADD COLUMN agy_send_now INTEGER")
	return err
}

func migrate124BotsKind(ctx context.Context, tx *sql.Tx) error {
	const (
		old   = "CHECK (kind IN ('claude','codex','grok'))"
		four  = "CHECK (kind IN ('claude','codex','grok','agy'))"
		five  = "CHECK (kind IN ('claude','codex','grok','agy','claude-api'))"
		six   = "CHECK (kind IN ('claude','codex','grok','agy','claude-api','openai-api'))"
		wider = "CHECK (kind IN ('claude','codex','grok','agy','muse','claude-api','openai-api'))"
	)
	var ddl string
	err := tx.QueryRowContext(ctx, "SELECT sql FROM sqlite_master WHERE type = 'table' AND name = 'bots'").Scan(&ddl)
	if err == sql.ErrNoRows {
		return nil
	}
	if err != nil {
		return err
	}
	if strings.Contains(ddl, wider) || (!strings.Contains(ddl, "CHECK (kind IN") && !strings.Contains(ddl, "CHECK(kind IN")) {
		return nil
	}
	previous := ""
	for _, check := range []string{six, five, four, old} {
		if strings.Contains(ddl, check) {
			previous = check
			break
		}
	}
	if previous == "" {
		return fmt.Errorf("bots 表的 kind CHECK 長得不認得，不敢就地放寬：%s", ddl)
	}
	var version int64
	if err := tx.QueryRowContext(ctx, "PRAGMA schema_version").Scan(&version); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, "PRAGMA writable_schema = ON"); err != nil {
		return err
	}
	_, updateErr := tx.ExecContext(ctx, "UPDATE sqlite_master SET sql = ? WHERE type = 'table' AND name = 'bots'", strings.Replace(ddl, previous, wider, 1))
	_, bumpErr := tx.ExecContext(ctx, fmt.Sprintf("PRAGMA schema_version = %d", version+1))
	if _, err := tx.ExecContext(context.WithoutCancel(ctx), "PRAGMA writable_schema = OFF"); err != nil {
		return err
	}
	if updateErr != nil {
		return fmt.Errorf("widen bots.kind CHECK: %w", updateErr)
	}
	if bumpErr != nil {
		return fmt.Errorf("bump schema_version after widening bots.kind CHECK: %w", bumpErr)
	}
	return nil
}
