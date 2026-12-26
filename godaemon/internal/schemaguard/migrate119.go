package schemaguard

import (
	"context"
	"database/sql"
)

const purgesTable119 = `CREATE TABLE remote_bot_dir_purges_v119 (
           bot_id TEXT NOT NULL,
           host TEXT NOT NULL,
           purged_at TEXT,
           attempts INTEGER NOT NULL DEFAULT 0,
           last_error TEXT,
           next_attempt_at TEXT,
           updated_at TEXT NOT NULL,
           PRIMARY KEY (bot_id, host)
         )`

const purgesBackfill119 = `INSERT INTO remote_bot_dir_purges (bot_id, host, purged_at, attempts, last_error, next_attempt_at, updated_at)
  SELECT b.id, p.host, CASE WHEN p.host = 'local' THEN strftime('%Y-%m-%dT%H:%M:%fZ', 'now') END,
         0, NULL, NULL, strftime('%Y-%m-%dT%H:%M:%fZ', 'now')
    FROM bots b JOIN projects p ON p.id = b.project_id
   WHERE b.deleted_at IS NOT NULL
     AND NOT EXISTS (SELECT 1 FROM remote_bot_dir_purges r WHERE r.bot_id = b.id)`

func migrate119RemotePurgesByHost(ctx context.Context, tx *sql.Tx) error {
	keyedByHost, err := queryBool(ctx, tx, "SELECT EXISTS(SELECT 1 FROM pragma_table_info('remote_bot_dir_purges') WHERE pk > 0 AND name = 'host')")
	if err != nil {
		return err
	}
	var stmts []string
	if !keyedByHost {
		stmts = append(stmts,
			"DROP TRIGGER IF EXISTS remote_bot_dir_purge_owed_on_host_move",
			"DROP TRIGGER IF EXISTS remote_bot_dir_purge_owed_on_project_delete",
			purgesTable119,
			`INSERT INTO remote_bot_dir_purges_v119 (bot_id, host, purged_at, attempts, last_error, next_attempt_at, updated_at)
                 SELECT bot_id, host, purged_at, attempts, last_error, next_attempt_at, updated_at FROM remote_bot_dir_purges`,
			"DROP TABLE remote_bot_dir_purges",
			"ALTER TABLE remote_bot_dir_purges_v119 RENAME TO remote_bot_dir_purges",
			purgesBackfill119,
		)
	}
	return execAll(ctx, tx, append(stmts, "DROP TRIGGER IF EXISTS remote_bot_dir_purge_owed_on_bot_delete", botsPurgeTrigger125)...)
}

func migrate120MessagesReplyQuote(ctx context.Context, tx *sql.Tx) error {
	return addColumnIfMissing(ctx, tx, "messages", "reply_quote_json", "TEXT")
}

func migrate121RelayOriginRequest(ctx context.Context, tx *sql.Tx) error {
	return addColumnIfMissing(ctx, tx, "relay_requests", "origin_request_id", "TEXT")
}

func migrate122AgyKickstarts(ctx context.Context, tx *sql.Tx) error {
	if err := addColumnIfMissing(ctx, tx, "identity_prefs", "agy_kickstart_disabled", "INTEGER NOT NULL DEFAULT 0"); err != nil {
		return err
	}
	return execAll(ctx, tx, `CREATE TABLE IF NOT EXISTS agy_kickstarts (
        quota_key TEXT NOT NULL,
        resets_at TEXT NOT NULL,
        state TEXT NOT NULL CHECK (state IN ('pending','done','failed')),
        attempts INTEGER NOT NULL DEFAULT 0,
        last_error TEXT,
        updated_at TEXT NOT NULL,
        PRIMARY KEY (quota_key, resets_at)
    )`)
}

func addColumnIfMissing(ctx context.Context, tx *sql.Tx, table, column, def string) error {
	exists, err := queryBool(ctx, tx, "SELECT EXISTS(SELECT 1 FROM pragma_table_info(?) WHERE name = ?)", table, column)
	if err != nil || exists {
		return err
	}
	return execAll(ctx, tx, "ALTER TABLE "+table+" ADD COLUMN "+column+" "+def)
}

func queryBool(ctx context.Context, tx *sql.Tx, query string, args ...any) (bool, error) {
	var v bool
	err := tx.QueryRowContext(ctx, query, args...).Scan(&v)
	return v, err
}

func execAll(ctx context.Context, tx *sql.Tx, stmts ...string) error {
	for _, stmt := range stmts {
		if _, err := tx.ExecContext(ctx, stmt); err != nil {
			return err
		}
	}
	return nil
}
