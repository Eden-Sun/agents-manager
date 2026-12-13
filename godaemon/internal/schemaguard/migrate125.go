package schemaguard

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
)

var botsColumns125 = []string{
	"id", "project_id", "name", "kind", "model", "effort", "fast", "persona",
	"instruction_files", "args_json", "autostart", "inject_hooks", "auto_approve",
	"identity", "env_json", "managed_by", "cwd", "herdr_session", "parent_bot_id",
	"hook_token", "deleted_at", "created_at", "is_primary", "position",
	"primary_position", "launch_rev", "role", "manager_use", "track",
	"runtime_override_json", "deleted_cfg_json",
}

func botsColumnList125() string { return strings.Join(botsColumns125, ", ") }

func checkBotsColumns125(ctx context.Context, tx *sql.Tx) error {
	rows, err := tx.QueryContext(ctx, "PRAGMA table_info(bots)")
	if err != nil {
		return err
	}
	defer rows.Close()
	have := map[string]bool{}
	for rows.Next() {
		var cid int
		var name, ctype string
		var notnull int
		var dflt sql.NullString
		var pk int
		if err := rows.Scan(&cid, &name, &ctype, &notnull, &dflt, &pk); err != nil {
			return err
		}
		have[name] = true
	}
	if err := rows.Err(); err != nil {
		return err
	}
	for _, col := range botsColumns125 {
		if !have[col] {
			return fmt.Errorf("bots 缺少預期欄位 %s，拒絕升級", col)
		}
		delete(have, col)
	}
	for col := range have {
		return fmt.Errorf("bots 有未預期欄位 %s，拒絕升級", col)
	}
	return nil
}

const botsNew125DDL = "CREATE TABLE bots_new (" + "\n  id TEXT PRIMARY KEY, project_id TEXT NOT NULL REFERENCES projects(id),\n  name TEXT NOT NULL, kind TEXT NOT NULL CHECK (kind IN ('claude','codex','grok','agy','muse','muse-claude','claude-api','openai-api')),\n  model TEXT,\n  effort TEXT,\n  fast INTEGER NOT NULL DEFAULT 0,\n  persona TEXT,\n  -- \u5df2\u68c4\u7528\uff08issue #213 \u52a0\u30012026-10-02 \u4f7f\u7528\u8005\u6c7a\u5b9a\u79fb\u9664\uff09\uff1a\u4e0d\u518d\u8b80\u5beb\uff1b\u6b04\u4f4d\u7559\u8457\u8b93\u820a DB \u7167\u958b\u3001\u4e5f\u4e0d\u7528\u5347 schema \u7248\u3002\n  instruction_files TEXT,\n  args_json TEXT NOT NULL DEFAULT '[]', autostart INTEGER NOT NULL DEFAULT 0,\n  inject_hooks INTEGER NOT NULL DEFAULT 1,\n  auto_approve INTEGER NOT NULL DEFAULT 1,\n  identity TEXT,\n  env_json TEXT NOT NULL DEFAULT '{}',\n  managed_by TEXT NOT NULL DEFAULT 'user',\n  cwd TEXT,\n  herdr_session TEXT,\n  -- A herdr agent the bot itself spawned (named `<parent agent name>-<suffix>`), adopted by\n  -- the reconcile and shown under its parent. NULL = a top-level bot.\n  parent_bot_id TEXT,\n  hook_token TEXT NOT NULL, deleted_at TEXT, created_at TEXT NOT NULL,\n  -- \u4f7f\u7528\u8005\u628a\u9019\u9846\u6a19\u6210\u300c\u4e3b\u8981\u57f7\u884c\u7684 bot\u300d\uff1a\u7d14\u986f\u793a\u7528\u7684\u91d8\u9078\uff08UI \u6a19\u984c\u5217\u4e0b\u9762\u90a3\u4e00\u5217\u6703\u628a\u5b83\u5011\u6392\u5728\n  -- \u6700\u524d\u9762\uff09\uff0c\u8ddf run \u7121\u95dc\uff0c\u6240\u4ee5\u4e0d\u9032 config.toml \u7684\u6295\u5f71\uff0c\u6539\u4e86\u4e5f\u4e0d\u7528\u91cd\u555f\u3002\u5b58\u5728 daemon \u800c\u4e0d\u662f\n  -- \u700f\u89bd\u5668\uff1a\u4f7f\u7528\u8005\u5728\u624b\u6a5f\u8207\u96fb\u8166\u4e0a\u8ffd\u7684\u662f\u540c\u4e00\u7d44 bot\u3002\n  is_primary INTEGER NOT NULL DEFAULT 0,\n  -- \u5074\u6b04\u9806\u5e8f = config.toml \u9663\u5217\u88e1\u7684\u4f4d\u7f6e\uff08`POST /api/order` \u5beb\u56de\u53bb\uff0c\u6295\u5f71\u6642\u586b\u9019\u88e1\uff09\u3002\n  -- \u6c92\u6709\u5b83\u7684\u8a71\u6e05\u55ae\u53ea\u80fd\u7167 created_at \u6392\uff0c\u6392\u5e8f\u5c31\u53ea\u80fd\u5b58\u5728\u700f\u89bd\u5668\uff0c\u6bcf\u53f0\u88dd\u7f6e\u5404\u81ea\u4e00\u4efd\u3002\n  position INTEGER NOT NULL DEFAULT 0\n, primary_position INTEGER NOT NULL DEFAULT 0, launch_rev TEXT, role TEXT, manager_use INTEGER NOT NULL DEFAULT 1, track TEXT, runtime_override_json TEXT, deleted_cfg_json TEXT" + ");"

const botsPurgeTrigger125 = "CREATE TRIGGER remote_bot_dir_purge_owed_on_bot_delete AFTER UPDATE OF deleted_at ON bots\n  WHEN OLD.deleted_at IS NULL AND NEW.deleted_at IS NOT NULL\nBEGIN\n  INSERT INTO remote_bot_dir_purges (bot_id, host, purged_at, attempts, last_error, next_attempt_at, updated_at)\n  SELECT NEW.id, p.host,\n         CASE WHEN p.host = 'local' THEN strftime('%Y-%m-%dT%H:%M:%fZ', 'now') END,\n         0, NULL, NULL, strftime('%Y-%m-%dT%H:%M:%fZ', 'now')\n    FROM projects p\n   WHERE p.id = NEW.project_id\n  ON CONFLICT(bot_id, host) DO UPDATE SET\n    purged_at = CASE WHEN excluded.host = 'local' THEN remote_bot_dir_purges.purged_at ELSE NULL END,\n    attempts = CASE WHEN excluded.host = 'local' THEN remote_bot_dir_purges.attempts ELSE 0 END,\n    last_error = CASE WHEN excluded.host = 'local' THEN remote_bot_dir_purges.last_error ELSE NULL END,\n    next_attempt_at = CASE WHEN excluded.host = 'local' THEN remote_bot_dir_purges.next_attempt_at ELSE NULL END,\n    updated_at = excluded.updated_at;\nEND"

func migrate125BotsKind(ctx context.Context, tx *sql.Tx) error {
	if _, err := tx.ExecContext(ctx, "PRAGMA legacy_alter_table = ON"); err != nil {
		return err
	}
	defer tx.ExecContext(ctx, "PRAGMA legacy_alter_table = OFF")
	if err := checkBotsColumns125(ctx, tx); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, botsNew125DDL); err != nil {
		return err
	}
	list := botsColumnList125()
	if _, err := tx.ExecContext(ctx, "INSERT INTO bots_new ("+list+") SELECT "+list+" FROM bots"); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, "DROP TABLE bots"); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, "ALTER TABLE bots_new RENAME TO bots"); err != nil {
		return err
	}
	for _, stmt := range []string{
		"CREATE UNIQUE INDEX bots_name_project_live ON bots(project_id, name) WHERE deleted_at IS NULL",
		"CREATE TRIGGER child_credential_bot_deleted AFTER DELETE ON bots BEGIN UPDATE child_credentials SET state='revoked' WHERE child_bot_id=OLD.id OR parent_bot_id=OLD.id; END",
		"CREATE TRIGGER child_credential_bot_unlinked AFTER UPDATE OF managed_by,parent_bot_id,deleted_at ON bots WHEN NEW.managed_by<>'child' OR NEW.parent_bot_id IS NOT OLD.parent_bot_id OR NEW.deleted_at IS NOT NULL BEGIN UPDATE child_credentials SET state='revoked' WHERE child_bot_id=NEW.id; END",
		botsPurgeTrigger125,
	} {
		if _, err := tx.ExecContext(ctx, stmt); err != nil {
			return err
		}
	}
	return nil
}
