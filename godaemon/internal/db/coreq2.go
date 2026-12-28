package db

import (
	"context"
	"fmt"
	"strings"
)

type Project struct {
	ID                 string  `db:"id"`
	Path               string  `db:"path"`
	Label              string  `db:"label"`
	Host               string  `db:"host"`
	WorkspaceID        *string `db:"workspace_id"`
	DeletedAt          *string `db:"deleted_at"`
	CreatedAt          string  `db:"created_at"`
	Position           int64   `db:"position,loose"`
	HandedOffTo        *string `db:"handed_off_to"`
	Mode               string  `db:"mode"`
	ExecutorPoolJSON   string  `db:"executor_pool_json"`
	RolePolicyJSON     string  `db:"role_policy_json"`
	DeputyBotID        *string `db:"deputy_bot_id"`
	DeputyAfterSec     *int64  `db:"deputy_after_sec"`
	ExecutorGrantsJSON string  `db:"executor_grants_json,loose"`
	SpecialistDispatch int64   `db:"specialist_dispatch"`
	WorkMode           int64   `db:"work_mode"`
	WorkModeSince      *string `db:"work_mode_since"`
}

func (Project) Table() string { return "projects" }

func ProjectByID(ctx context.Context, q CoreConn, id string) (*Project, error) {
	return Fetch[Project](ctx, q, id)
}

func AllActiveRuns(ctx context.Context, q CoreConn) ([]Run, error) {
	return queryRecords[Run](ctx, q, "SELECT "+columnsOf[Run]("")+" FROM runs WHERE state IN ('starting','running','stopping')")
}

func InFlightTurn(ctx context.Context, q CoreConn, runID string) (*Turn, error) {
	return queryFirst[Turn](ctx, q, "SELECT "+columnsOf[Turn]("")+" FROM turns WHERE run_id = ? AND status = 'in_flight'", runID)
}

func CurrentTurnOfRunSQL(run string) string {
	return "COALESCE((SELECT id FROM turns WHERE run_id=" + run + " AND status='in_flight'),(SELECT id FROM turns WHERE run_id=" + run + " ORDER BY COALESCE(delivered_at,created_at) DESC,created_at DESC,rowid DESC LIMIT 1))"
}

func QueuedTurn(ctx context.Context, q CoreConn, conversationID string) (*Turn, error) {
	return queryFirst[Turn](ctx, q, "SELECT "+columnsOf[Turn]("")+" FROM turns WHERE conversation_id = ? AND status = 'queued' ORDER BY CASE queue_class WHEN 'user' THEN 0 WHEN 'relay' THEN 1 ELSE 2 END, created_at, id LIMIT 1", conversationID)
}

func QueuedTurnForBot(ctx context.Context, q CoreConn, botID string) (*Turn, error) {
	return queryFirst[Turn](ctx, q, "SELECT "+columnsOf[Turn]("t")+" FROM turns t JOIN conversations c ON c.id = t.conversation_id WHERE c.bot_id = ? AND t.status = 'queued' ORDER BY CASE t.queue_class WHEN 'user' THEN 0 WHEN 'relay' THEN 1 ELSE 2 END, t.created_at, t.id LIMIT 1", botID)
}

func ShareWorkspace(ctx context.Context, q CoreConn, botID string) (*string, error) {
	return scalarString(ctx, q, "SELECT workspace FROM shared_bots WHERE bot_id = ?", botID)
}

func IsShareBot(ctx context.Context, q CoreConn, botID string) (bool, error) {
	ws, err := ShareWorkspace(ctx, q, botID)
	return ws != nil, err
}

func CagedWorkspace(ctx context.Context, q CoreConn, botID string) (*string, error) {
	return scalarString(ctx, q, "SELECT workspace FROM shared_bots WHERE bot_id = ? AND profile = 'restricted'", botID)
}

func IsCaged(ctx context.Context, q CoreConn, botID string) (bool, error) {
	ws, err := CagedWorkspace(ctx, q, botID)
	return ws != nil, err
}

func columnsOf[T Record](alias string) string {
	fields := fieldsOf[T]()
	parts := make([]string, len(fields))
	for i, f := range fields {
		parts[i] = quoteIdent(f.name)
		if alias != "" {
			parts[i] = quoteIdent(alias) + "." + parts[i]
		}
	}
	return strings.Join(parts, ", ")
}

func queryRecords[T Record](ctx context.Context, q CoreConn, stmt string, args ...any) ([]T, error) {
	rows, err := q.QueryContext(ctx, stmt, args...)
	if err != nil {
		return nil, fmt.Errorf("query %s：%w", tableOf[T](), err)
	}
	defer rows.Close()
	var out []T
	for rows.Next() {
		v, err := scanRecord[T](rows)
		if err != nil {
			return nil, fmt.Errorf("query %s：%w", tableOf[T](), err)
		}
		out = append(out, v)
	}
	return out, rows.Err()
}

func queryFirst[T Record](ctx context.Context, q CoreConn, stmt string, args ...any) (*T, error) {
	rows, err := q.QueryContext(ctx, stmt, args...)
	if err != nil {
		return nil, fmt.Errorf("query %s：%w", tableOf[T](), err)
	}
	defer rows.Close()
	if !rows.Next() {
		return nil, rows.Err()
	}
	v, err := scanRecord[T](rows)
	if err != nil {
		return nil, fmt.Errorf("query %s：%w", tableOf[T](), err)
	}
	return &v, nil
}

func scalarString(ctx context.Context, q CoreConn, stmt string, args ...any) (*string, error) {
	rows, err := q.QueryContext(ctx, stmt, args...)
	if err != nil {
		return nil, fmt.Errorf("query：%w", err)
	}
	defer rows.Close()
	if !rows.Next() {
		return nil, rows.Err()
	}
	var s string
	if err := rows.Scan(StrictDests(&s)...); err != nil {
		return nil, fmt.Errorf("query：%w", err)
	}
	return &s, nil
}

func CodexBots(ctx context.Context, q CoreConn) ([]Bot, error) {
	return queryRecords[Bot](ctx, q, "SELECT "+columnsOf[Bot]("")+" FROM bots WHERE kind = 'codex' AND deleted_at IS NULL")
}
