package store

import (
	"context"
	"database/sql"
	"fmt"
	"strings"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
)

const (
	selectOpenRequestAt = `SELECT created_at FROM supervisor_inbox
          WHERE supervisor_id=? AND kind='bot_request' AND state IN ('pending','delivered') AND bot_id=?
            AND json_extract(payload_json,'$.fingerprint')=? AND created_at >= ?
          ORDER BY created_at DESC, rowid DESC LIMIT 1`

	countQuietInboxEvent = `SELECT COUNT(*) FROM supervisor_inbox
                  WHERE supervisor_id=? AND id=?
                    AND (bot_id=? OR json_extract(payload_json,'$.from_bot_id') IN (?, ?)
                         OR (? IS NOT NULL AND {owner}=?))`

	countQuietAssignment = "SELECT COUNT(*) FROM supervisor_assignments WHERE supervisor_id=? AND (id=? OR client_request_id=?) AND target_bot_id=?"

	selectBotIdentity = "SELECT id, name, hook_token, deleted_at FROM bots WHERE id = ?"

	selectInboxByEventKey = "SELECT id, payload_json, state FROM supervisor_inbox WHERE supervisor_id=? AND event_key=?"

	selectInboxState = "SELECT state FROM supervisor_inbox WHERE id=?"

	updateInboxRoleWake = "UPDATE supervisor_inbox SET role=?, wake=? WHERE id=?"
)

type BotRecord struct {
	ID        string
	Name      string
	HookToken string
	Deleted   bool
}

func OpenRequestCreatedAt(ctx context.Context, q db.CoreConn, supervisorID, botID, fingerprint, since string) (*string, error) {
	return optionalString(ctx, q, selectOpenRequestAt, supervisorID, botID, fingerprint, since)
}

func QuietInboxEventMatches(ctx context.Context, q db.CoreConn, supervisorID, replyTo, from, toBot string, sender *string) (int64, error) {
	stmt := strings.ReplaceAll(countQuietInboxEvent, "{owner}", ownerExpr)
	return selectIntTx(ctx, q, stmt, supervisorID, replyTo, from, from, toBot, sender, sender)
}

func QuietAssignmentMatches(ctx context.Context, q db.CoreConn, supervisorID, replyTo, from string) (int64, error) {
	return selectIntTx(ctx, q, countQuietAssignment, supervisorID, replyTo, replyTo, from)
}

func LookupBot(ctx context.Context, q db.CoreConn, id string) (BotRecord, bool, error) {
	rows, err := q.QueryContext(ctx, selectBotIdentity, id)
	if err != nil {
		return BotRecord{}, false, fmt.Errorf("select bots：%w", err)
	}
	defer rows.Close()
	if !rows.Next() {
		return BotRecord{}, false, rows.Err()
	}
	var b BotRecord
	var deleted sql.NullString
	if err := rows.Scan(db.StrictDests(&b.ID, &b.Name, &b.HookToken, &deleted)...); err != nil {
		return BotRecord{}, false, fmt.Errorf("scan bots：%w", err)
	}
	b.Deleted = deleted.Valid
	return b, true, rows.Err()
}

type InboxEventByKey struct {
	ID          string
	PayloadJSON string
	State       string
}

func InboxEventByEventKey(ctx context.Context, q db.CoreConn, supervisorID, eventKey string) (InboxEventByKey, error) {
	rows, err := q.QueryContext(ctx, selectInboxByEventKey, supervisorID, eventKey)
	if err != nil {
		return InboxEventByKey{}, fmt.Errorf("select supervisor_inbox by event_key：%w", err)
	}
	defer rows.Close()
	if !rows.Next() {
		return InboxEventByKey{}, fmt.Errorf("supervisor_inbox event_key %q not found", eventKey)
	}
	var e InboxEventByKey
	if err := rows.Scan(db.StrictDests(&e.ID, &e.PayloadJSON, &e.State)...); err != nil {
		return InboxEventByKey{}, fmt.Errorf("scan supervisor_inbox：%w", err)
	}
	return e, rows.Err()
}

func SetInboxRoleWake(ctx context.Context, q db.CoreConn, id, role string, wake bool) error {
	w := int64(0)
	if wake {
		w = 1
	}
	_, err := execRows(ctx, q, updateInboxRoleWake, role, w, id)
	return err
}

func InboxState(ctx context.Context, q db.CoreConn, id string) (string, error) {
	rows, err := q.QueryContext(ctx, selectInboxState, id)
	if err != nil {
		return "", fmt.Errorf("select supervisor_inbox state：%w", err)
	}
	defer rows.Close()
	if !rows.Next() {
		return "", fmt.Errorf("supervisor_inbox %q not found", id)
	}
	var s string
	if err := rows.Scan(db.StrictDests(&s)...); err != nil {
		return "", fmt.Errorf("scan supervisor_inbox state：%w", err)
	}
	return s, rows.Err()
}
