package ledger

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"unicode"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/api/apierr"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
)

var ErrNeedsRust = errors.New("ledger: only the Rust daemon can answer this")

type NewItem struct {
	Title          string
	Status         *string
	OwnerBotID     *string
	Deliverable    string
	NextStep       string
	WaitFor        *string
	DueAt          *string
	RelayRequestID *string
}

type Patch struct {
	Op                                    string
	Title, Status, Deliverable, NextStep  *string
	WaitFor, DueAt, OwnerBotID, DeploySHA *string
	CloseReason                           *string
	MergeInto                             string
}

type event struct {
	itemID, projectID, actor, action         string
	fromOwner, toOwner, fromStatus, toStatus *string
	version                                  int64
}

func Invalid(message string) *apierr.Error {
	return &apierr.Error{Status: http.StatusBadRequest, Body: map[string]any{"error": "bad_request", "reason": "invalid_ledger_field", "message": message}}
}

func BadField(field, message string) *apierr.Error {
	e := Invalid(message)
	e.Body["field"] = field
	return e
}

func notFound() *apierr.Error {
	return &apierr.Error{Status: http.StatusNotFound, Body: map[string]any{"error": "not_found", "reason": "ledger_item_not_found"}}
}

func conflict(current Item) *apierr.Error {
	return &apierr.Error{Status: http.StatusConflict, Body: map[string]any{
		"error": "ledger_version_conflict", "current_version": current.Version, "current_owner_bot_id": current.OwnerBotID,
	}}
}

func rustDebug(s string) (string, bool) {
	var out strings.Builder
	out.WriteByte('"')
	for _, c := range s {
		switch {
		case c == '"' || c == '\\':
			out.WriteByte('\\')
			out.WriteRune(c)
		case c == '\n':
			out.WriteString(`\n`)
		case c == '\r':
			out.WriteString(`\r`)
		case c == '\t':
			out.WriteString(`\t`)
		case c >= ' ' && c <= '~', c >= 0x4e00 && c <= 0x9fff && unicode.IsLetter(c):
			out.WriteRune(c)
		default:
			return "", false
		}
	}
	out.WriteByte('"')
	return out.String(), true
}

func checkStatus(status string) error {
	if slices.Contains(Statuses, status) {
		return nil
	}
	quoted, ok := rustDebug(status)
	if !ok {
		return ErrNeedsRust
	}
	return Invalid("未知的狀態 " + quoted)
}

func normalizeDeploySHA(raw string) (*string, error) {
	t := strings.TrimSpace(raw)
	if t == "" {
		return nil, nil
	}
	if !isSHA(t) {
		return nil, Invalid("deploy_sha 必須是 7–40 位 hex（空字串＝清掉）")
	}
	t = strings.ToLower(t)
	return &t, nil
}

func exists(ctx context.Context, tx *sql.Tx, query string, args ...any) (bool, error) {
	var one int
	err := tx.QueryRowContext(ctx, query, args...).Scan(&one)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	return err == nil, err
}

func isManagementActor(ctx context.Context, tx *sql.Tx, projectID, botID string) (bool, error) {
	deputy, err := exists(ctx, tx, "SELECT 1 FROM projects WHERE id = ? AND deputy_bot_id = ? AND deleted_at IS NULL", projectID, botID)
	if err != nil || deputy {
		return deputy, err
	}
	return exists(ctx, tx, `SELECT 1 FROM bots b JOIN projects p ON p.id = b.project_id
		WHERE b.id = ? AND b.project_id = ? AND b.managed_by = 'user' AND b.parent_bot_id IS NULL AND b.deleted_at IS NULL AND p.deleted_at IS NULL
		  AND ((p.mode = 'expert' AND b.role = 'manager') OR p.mode = 'parent_child')`, botID, projectID)
}

func checkOwner(ctx context.Context, tx *sql.Tx, projectID string, owner *string) error {
	if owner == nil {
		return nil
	}
	ok, err := isManagementActor(ctx, tx, projectID, *owner)
	if err != nil || ok {
		return err
	}
	return Invalid("承辦人必須是這個專案的管理入口（管理者或副管理者），執行者不承辦帳本項目")
}

func record(ctx context.Context, tx *sql.Tx, e event) error {
	_, err := tx.ExecContext(ctx, `INSERT INTO ledger_events (id, item_id, project_id, actor, action, from_owner, to_owner, from_status, to_status, version, detail_json, created_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, '{}', ?)`,
		db.NewULID(), e.itemID, e.projectID, e.actor, e.action, e.fromOwner, e.toOwner, e.fromStatus, e.toStatus, e.version, db.Now())
	return err
}

func one(ctx context.Context, tx *sql.Tx, where string, args ...any) (Item, error) {
	item, err := Scan(tx.QueryRowContext(ctx, "SELECT "+Columns+" FROM ledger_items WHERE "+where, args...))
	if errors.Is(err, sql.ErrNoRows) {
		return item, notFound()
	}
	return item, err
}

func insert(ctx context.Context, tx *sql.Tx, projectID string, sourceMessageID, sourceTurnID *string, ordinal int64, status string, owner *string, in NewItem) (string, error) {
	var code int64
	if err := tx.QueryRowContext(ctx, "SELECT COALESCE(MAX(code_no), 0) + 1 FROM ledger_items WHERE project_id = ?", projectID).Scan(&code); err != nil {
		return "", err
	}
	id, now := db.NewULID(), db.Now()
	_, err := tx.ExecContext(ctx, `INSERT INTO ledger_items (id, project_id, code_no, source_message_id, source_turn_id, ordinal, title, status, accountable_role, owner_bot_id, deliverable, next_step, wait_for, due_at, relay_request_id, version, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, 1, ?, ?)`,
		id, projectID, code, sourceMessageID, sourceTurnID, ordinal, in.Title, status, accountableRole, owner, in.Deliverable, in.NextStep, in.WaitFor, in.DueAt, in.RelayRequestID, now, now)
	return id, err
}

const MessageInProject = "SELECT 1 FROM messages m JOIN conversations c ON c.id = m.conversation_id JOIN bots b ON b.id = c.bot_id WHERE m.id = ? AND b.project_id = ?"

func CommitInTx(ctx context.Context, tx *sql.Tx, projectID, actor string, sourceMessageID *string, in NewItem) (Item, error) {
	status := "following"
	if in.Status != nil {
		status = *in.Status
	}
	if err := checkStatus(status); err != nil {
		return Item{}, err
	}
	if err := checkOwner(ctx, tx, projectID, in.OwnerBotID); err != nil {
		return Item{}, err
	}
	var ordinal int64
	if sourceMessageID != nil {
		owned, err := exists(ctx, tx, MessageInProject, *sourceMessageID, projectID)
		if err != nil {
			return Item{}, err
		}
		if !owned {
			return Item{}, Invalid("source_message_id 不屬於這個專案")
		}
		if err := tx.QueryRowContext(ctx, "SELECT COALESCE(MAX(ordinal), 0) + 1 FROM ledger_items WHERE project_id = ? AND source_message_id = ?", projectID, *sourceMessageID).Scan(&ordinal); err != nil {
			return Item{}, err
		}
	}
	id, err := insert(ctx, tx, projectID, sourceMessageID, nil, ordinal, status, in.OwnerBotID, in)
	if err != nil {
		return Item{}, err
	}
	if err := record(ctx, tx, event{itemID: id, projectID: projectID, actor: actor, action: "commit", toOwner: in.OwnerBotID, toStatus: &status, version: 1}); err != nil {
		return Item{}, err
	}
	return one(ctx, tx, "id = ?", id)
}

func SplitInTx(ctx context.Context, tx *sql.Tx, projectID, actor, sourceMessageID string, items []NewItem) ([]Item, error) {
	for _, in := range items {
		if err := checkOwner(ctx, tx, projectID, in.OwnerBotID); err != nil {
			return nil, err
		}
	}
	base, err := one(ctx, tx, "project_id = ? AND source_message_id = ? AND ordinal = 0", projectID, sourceMessageID)
	if err != nil {
		return nil, err
	}
	split, err := exists(ctx, tx, "SELECT 1 FROM ledger_items WHERE project_id = ? AND source_message_id = ? AND ordinal > 0 LIMIT 1", projectID, sourceMessageID)
	if err != nil {
		return nil, err
	}
	if split {
		return nil, Invalid("這則訊息已經拆過項")
	}
	for k, in := range items {
		status := "untriaged"
		if k == 0 {
			status = base.Status
		}
		if in.Status != nil {
			status = *in.Status
		}
		if err := checkStatus(status); err != nil {
			return nil, err
		}
		owner := in.OwnerBotID
		if owner == nil {
			owner = base.OwnerBotID
		}
		e := event{projectID: projectID, actor: actor, action: "split", toOwner: owner, toStatus: &status, version: 1}
		if k == 0 {
			e.itemID, e.fromOwner, e.fromStatus, e.version = base.ID, base.OwnerBotID, &base.Status, base.Version+1
			_, err = tx.ExecContext(ctx, "UPDATE ledger_items SET title = ?, status = ?, owner_bot_id = ?, deliverable = ?, next_step = ?, wait_for = ?, due_at = ?, version = ?, updated_at = ? WHERE id = ? AND version = ?",
				in.Title, status, owner, in.Deliverable, in.NextStep, in.WaitFor, in.DueAt, e.version, db.Now(), base.ID, base.Version)
		} else {
			e.itemID, err = insert(ctx, tx, projectID, &sourceMessageID, base.SourceTurnID, int64(k), status, owner, in)
		}
		if err != nil {
			return nil, err
		}
		if err := record(ctx, tx, e); err != nil {
			return nil, err
		}
	}
	rows, err := tx.QueryContext(ctx, "SELECT "+Columns+" FROM ledger_items WHERE project_id = ? AND source_message_id = ? ORDER BY ordinal", projectID, sourceMessageID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var all []Item
	for rows.Next() {
		item, err := Scan(rows)
		if err != nil {
			return nil, err
		}
		all = append(all, item)
	}
	return all, rows.Err()
}

func resolveID(ctx context.Context, tx *sql.Tx, projectID, ref string) (string, error) {
	column, value := "id", any(ref)
	if len(ref) > 1 && len(ref) <= 12 && (ref[0] == 'L' || ref[0] == 'l') {
		if n, err := strconv.ParseInt(ref[1:], 10, 64); err == nil && n > 0 {
			column, value = "code_no", n
		}
	}
	var id string
	err := tx.QueryRowContext(ctx, "SELECT id FROM ledger_items WHERE project_id = ? AND "+column+" = ?", projectID, value).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return "", notFound()
	}
	return id, err
}

func PatchInTx(ctx context.Context, tx *sql.Tx, projectID, ref string, expectedVersion int64, actor string, p Patch) (Item, error) {
	if p.Op == "claim" || p.Op == "handback" || p.Op == "update" {
		if err := checkOwner(ctx, tx, projectID, p.OwnerBotID); err != nil {
			return Item{}, err
		}
	}
	id, err := resolveID(ctx, tx, projectID, ref)
	if err != nil {
		return Item{}, err
	}
	cur, err := one(ctx, tx, "id = ? AND project_id = ?", id, projectID)
	if err != nil {
		return Item{}, err
	}
	if cur.Version != expectedVersion {
		return Item{}, conflict(cur)
	}
	next, action, err := apply(ctx, tx, projectID, cur, p)
	if err != nil {
		return Item{}, err
	}
	if next.MayHaveDeployState() {
		return Item{}, ErrNeedsRust
	}
	version := cur.Version + 1
	res, err := tx.ExecContext(ctx, `UPDATE ledger_items SET title = ?, status = ?, owner_bot_id = ?, deliverable = ?, next_step = ?, wait_for = ?, due_at = ?, merged_into_id = ?, close_reason = ?, deploy_sha = ?, version = ?, updated_at = ?
		WHERE id = ? AND version = ?`,
		next.Title, next.Status, next.OwnerBotID, next.Deliverable, next.NextStep, next.WaitFor, next.DueAt, next.MergedIntoID, next.CloseReason, next.DeploySHA, version, db.Now(), id, expectedVersion)
	if err != nil {
		return Item{}, err
	}
	if n, err := res.RowsAffected(); err != nil || n != 1 {
		if err != nil {
			return Item{}, err
		}
		return Item{}, conflict(cur)
	}
	if err := record(ctx, tx, event{itemID: id, projectID: projectID, actor: actor, action: action,
		fromOwner: cur.OwnerBotID, toOwner: next.OwnerBotID, fromStatus: &cur.Status, toStatus: &next.Status, version: version}); err != nil {
		return Item{}, err
	}
	return one(ctx, tx, "id = ?", id)
}

func apply(ctx context.Context, tx *sql.Tx, projectID string, cur Item, p Patch) (Item, string, error) {
	next := cur
	switch p.Op {
	case "claim":
		next.OwnerBotID = p.OwnerBotID
	case "handback":
		next.OwnerBotID = p.OwnerBotID
	case "merge":
		target, err := resolveID(ctx, tx, projectID, p.MergeInto)
		var missing *apierr.Error
		if errors.As(err, &missing) {
			return next, "", Invalid("併入的目標不在這個專案")
		}
		if err != nil {
			return next, "", err
		}
		if target == cur.ID {
			return next, "", Invalid("不能併入自己")
		}
		reason := "merged"
		next.Status, next.MergedIntoID, next.CloseReason = "merged", &target, &reason
	case "cancel":
		next.Status, next.CloseReason = "cancelled", p.CloseReason
	case "update":
		if p.Status != nil {
			if err := checkStatus(*p.Status); err != nil {
				return next, "", err
			}
			next.Status = *p.Status
		}
		set := func(dst *string, v *string) {
			if v != nil {
				*dst = *v
			}
		}
		set(&next.Title, p.Title)
		set(&next.Deliverable, p.Deliverable)
		set(&next.NextStep, p.NextStep)
		if p.WaitFor != nil {
			next.WaitFor = p.WaitFor
			if *p.WaitFor == "" {
				next.WaitFor = nil
			}
		}
		keep := func(dst **string, v *string) {
			if v != nil {
				*dst = v
			}
		}
		keep(&next.DueAt, p.DueAt)
		keep(&next.OwnerBotID, p.OwnerBotID)
		keep(&next.CloseReason, p.CloseReason)
		if p.DeploySHA != nil {
			sha, err := normalizeDeploySHA(*p.DeploySHA)
			if err != nil {
				return next, "", err
			}
			next.DeploySHA = sha
		}
		if cur.Status == "untriaged" && next.Status != "untriaged" {
			return next, "triage", nil
		}
		return next, "status", nil
	}
	return next, p.Op, nil
}
