package db

import (
	"context"
	"database/sql"
	"fmt"
	"log/slog"
	"strings"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/rstime"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/serdejson"
)

const legacyFixesMarker = "boot-legacy-fixes-v1"

var legacyFixes = []string{
	`WITH numbered AS MATERIALIZED (
			SELECT id, (SELECT COALESCE(MAX(code_no),0) FROM schedules) + row_number() OVER (ORDER BY created_at,id) AS n
			FROM schedules WHERE code_no=0)
		UPDATE schedules SET code_no=numbered.n FROM numbered WHERE schedules.id=numbered.id`,
	`UPDATE turns SET restamp_pending=1
		  WHERE restamp_pending=0 AND delivered_at IS NOT NULL
		    AND julianday(delivered_at) - julianday(created_at) > 5.0 / 86400.0
		    AND EXISTS (SELECT 1 FROM messages m WHERE m.turn_id=turns.id AND m.role='user'
		                 AND m.sent_via IS NULL AND m.created_at < turns.delivered_at)`,
	"UPDATE messages SET keep_warm=1 WHERE keep_warm=0 AND turn_id IN (SELECT t.id FROM turns t WHERE " + KeepWarmCridSQL("t.client_request_id") + ")",
	`UPDATE supervisor_incidents SET kind='role_unavailable'
		  WHERE kind='responder_needs_login' AND resource IN ('patrol','responder')
		    AND NOT EXISTS (SELECT 1 FROM supervisor_incidents b
		      WHERE b.supervisor_id=supervisor_incidents.supervisor_id AND b.kind='role_unavailable'
		        AND b.resource=supervisor_incidents.resource AND b.status='open')`,
	`UPDATE supervisor_inbox SET claimed_by=NULL WHERE claimed_by='patrol'
		AND state='pending' AND acked_by IS NULL AND notify_turn_id IS NULL AND delivered_at IS NULL`,
}

var everyBootFixes = []string{
	`UPDATE bots SET model=CASE model WHEN 'gpt-5.6-luna' THEN 'gpt-6-luna' ELSE 'gpt-6-sol' END
		  WHERE kind='codex' AND model IN ('gpt-5.6-sol','gpt-5.6-terra','gpt-5.6-luna')`,
	`UPDATE turns SET delivery_verified=1 WHERE delivery_verified=0 AND status='completed'
		  AND native_turn_id IS NOT NULL AND source_event_id IS NOT NULL`,
}

func backfillLive(ctx context.Context, conn *sql.DB) error {
	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	first, err := execN(ctx, tx, "INSERT OR IGNORE INTO release_triage_migrations (name) VALUES (?)", legacyFixesMarker)
	if err != nil {
		return err
	}
	if first > 0 {
		if err := runLegacyFixes(ctx, tx); err != nil {
			return err
		}
	}
	for _, stmt := range everyBootFixes {
		if _, err := tx.ExecContext(ctx, stmt); err != nil {
			return err
		}
	}
	if err := normalizeReadMarks(ctx, tx); err != nil {
		return err
	}
	if err := backfillIssueCreates(ctx, tx); err != nil {
		return err
	}
	return tx.Commit()
}

func runLegacyFixes(ctx context.Context, tx *sql.Tx) error {
	for _, stmt := range legacyFixes {
		if _, err := tx.ExecContext(ctx, stmt); err != nil {
			return err
		}
	}
	if _, err := tx.ExecContext(ctx, "UPDATE supervisor_incidents SET status='resolved', resolved_at=? WHERE kind='responder_needs_login' AND status='open'", Now()); err != nil {
		return err
	}
	_, err := tx.ExecContext(ctx, retireLegacySleepMarkers)
	return err
}

func normalizeReadMarks(ctx context.Context, tx *sql.Tx) error {
	now := Now()
	var updates [][2]string
	err := scanEach(ctx, tx, "SELECT bot_id, read_at FROM bot_reads", nil, func(rows *sql.Rows) error {
		var bot, at string
		if err := rows.Scan(StrictDests(&bot, &at)...); err != nil {
			return err
		}
		parsed, ok := rstime.ParseRFC3339(strings.TrimSpace(at))
		if !ok {
			slog.Warn("bot_reads.read_at is not RFC 3339; left unchanged", "bot_id", bot)
			return nil
		}
		if fixed := min(parsed.ISOMillis(), now); fixed != at {
			updates = append(updates, [2]string{fixed, bot})
		}
		return nil
	})
	if err != nil {
		return err
	}
	for _, pair := range updates {
		if _, err := tx.ExecContext(ctx, "UPDATE bot_reads SET read_at=? WHERE bot_id=?", pair[0], pair[1]); err != nil {
			return err
		}
	}
	return nil
}

func backfillIssueCreates(ctx context.Context, tx *sql.Tx) error {
	n, err := execN(ctx, tx, "INSERT OR IGNORE INTO release_triage_migrations (name) VALUES ('issue-create-summary-v1')")
	if err != nil || n == 0 {
		return err
	}
	return scanEach(ctx, tx, "SELECT kind, version, issue_numbers_json FROM release_triage", nil, func(rows *sql.Rows) error {
		var kind, version, raw string
		if err := rows.Scan(StrictDests(&kind, &version, &raw)...); err != nil {
			return err
		}
		var issues []struct {
			CreatedAt string `json:"created_at"`
			Comment   bool   `json:"comment" serde:"default"`
		}
		if err := serdejson.UnmarshalString(raw, &issues); err != nil {
			slog.Warn("release-triage historical issue refs are malformed; skipping quota summary backfill", "kind", kind, "version", version)
			return nil
		}
		for _, issue := range issues {
			t, ok := rstime.ParseRFC3339(issue.CreatedAt)
			if !ok || issue.Comment {
				continue
			}
			at := strings.TrimSuffix(t.ISOMillis(), "Z") + fmt.Sprintf("%06dZ", t.Instant.Nanosecond()%1000000)
			if _, err := tx.ExecContext(ctx, "INSERT INTO release_triage_issue_creates (kind, version, created_at) VALUES (?, ?, ?)", kind, version, at); err != nil {
				return err
			}
		}
		return nil
	})
}

const retireLegacySleepMarkers = `DELETE FROM bot_sleeps AS s WHERE EXISTS (
             SELECT 1 FROM runs r JOIN hook_events e ON e.bot_id=r.bot_id
             WHERE r.bot_id=s.bot_id AND julianday(r.started_at)>julianday(s.slept_at)
             AND e.provider='claude' AND CASE WHEN json_valid(e.body_json) THEN
             json_extract(e.body_json,'$.run_id')=r.id
             AND json_extract(e.body_json,'$.payload.hook_event_name')='SessionStart'
             AND json_extract(e.body_json,'$.payload.session_id')=r.native_session_id
             AND NULLIF(trim(r.native_session_id),'') IS NOT NULL
             AND COALESCE(json_extract(e.body_json,'$.payload.agent_id'),'')=''
             AND COALESCE(json_extract(e.body_json,'$.payload.agent_type'),'')=''
             AND COALESCE(json_extract(e.body_json,'$.truncated'),0)=0 END)`
