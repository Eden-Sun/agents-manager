package ledger

import (
	"cmp"
	"context"
	"database/sql"
	"fmt"
	"slices"
	"strings"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/rstime"
)

const StartupDigestLimit = 8

const (
	sqlCountProject = "SELECT status, owner_bot_id, due_at FROM ledger_items WHERE project_id = ?"
	sqlActionable   = "SELECT " + Columns + " FROM ledger_items WHERE project_id = ? AND status IN " + openSQL + " AND (owner_bot_id = ? OR owner_bot_id IS NULL)"
	sqlTopManager   = `SELECT b.id FROM bots b JOIN projects p ON p.id = b.project_id
         WHERE b.project_id = ? AND b.managed_by = 'user' AND b.parent_bot_id IS NULL AND b.deleted_at IS NULL AND p.deleted_at IS NULL
           AND ((p.mode = 'expert' AND b.role = 'manager') OR p.mode = 'parent_child')
         ORDER BY b.created_at, b.id LIMIT 1`
)

type Querier interface {
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
}

type Counts struct {
	Untriaged  int64 `json:"untriaged"`
	Following  int64 `json:"following"`
	Clarifying int64 `json:"clarifying"`
	Answered   int64 `json:"answered"`
	Done       int64 `json:"done"`
	Orphaned   int64 `json:"orphaned"`
	Due        int64 `json:"due"`
}

func queryOne(ctx context.Context, q Querier, stmt string, args []any, dst ...any) (bool, error) {
	rows, err := q.QueryContext(ctx, stmt, args...)
	if err != nil {
		return false, err
	}
	defer rows.Close()
	if !rows.Next() {
		return false, rows.Err()
	}
	return true, rows.Scan(dst...)
}

func exists(ctx context.Context, q Querier, query string, args ...any) (bool, error) {
	var one int
	return queryOne(ctx, q, query, args, &one)
}

func inTx(ctx context.Context, s *db.CoreStore, fn func(tx *sql.Tx) error) error {
	return s.Write(ctx, func(q db.CoreConn) error {
		tx, ok := q.(*sql.Tx)
		if !ok {
			return errNotTx
		}
		return fn(tx)
	})
}

func cmpTS(a, b string) int {
	ta, okA := rstime.ParseRFC3339(a)
	tb, okB := rstime.ParseRFC3339(b)
	if okA && okB {
		return ta.Compare(tb)
	}
	return strings.Compare(a, b)
}

func isDue(dueAt *string, now string) bool {
	return dueAt != nil && cmpTS(*dueAt, now) <= 0
}

func IsProjectManagementActor(ctx context.Context, q Querier, projectID, botID string) (bool, error) {
	deputy, err := exists(ctx, q, "SELECT 1 FROM projects WHERE id = ? AND deputy_bot_id = ? AND deleted_at IS NULL", projectID, botID)
	if err != nil || deputy {
		return deputy, err
	}
	return exists(ctx, q, `SELECT 1 FROM bots b JOIN projects p ON p.id = b.project_id
         WHERE b.id = ? AND b.project_id = ? AND b.managed_by = 'user' AND b.parent_bot_id IS NULL AND b.deleted_at IS NULL AND p.deleted_at IS NULL
           AND ((p.mode = 'expert' AND b.role = 'manager') OR p.mode = 'parent_child')`, botID, projectID)
}

func CountProject(ctx context.Context, q Querier, projectID string) (Counts, error) {
	now := db.Now()
	rows, err := q.QueryContext(ctx, sqlCountProject, projectID)
	if err != nil {
		return Counts{}, err
	}
	defer rows.Close()
	var c Counts
	for rows.Next() {
		var status string
		var owner, due *string
		if err := rows.Scan(db.StrictDests(&status, &owner, &due)...); err != nil {
			return Counts{}, err
		}
		switch status {
		case "untriaged":
			c.Untriaged++
		case "following":
			c.Following++
		case "clarifying":
			c.Clarifying++
		case "answered":
			c.Answered++
		case "done":
			c.Done++
		}
		if slices.Contains(OpenStatuses, status) {
			if owner == nil {
				c.Orphaned++
			}
			if isDue(due, now) {
				c.Due++
			}
		}
	}
	return c, rows.Err()
}

func QueryActionableForActor(ctx context.Context, q Querier, projectID, botID string, currentMessageID *string, limit int) ([]Item, Counts, error) {
	now := db.Now()
	rows, err := queryItems(ctx, q, sqlActionable, projectID, botID)
	if err != nil {
		return nil, Counts{}, err
	}
	var c Counts
	for _, it := range rows {
		switch it.Status {
		case "untriaged":
			c.Untriaged++
		case "following":
			c.Following++
		default:
			c.Clarifying++
		}
		if it.OwnerBotID == nil {
			c.Orphaned++
		}
		if isDue(it.DueAt, now) {
			c.Due++
		}
	}
	rank := func(it Item) int {
		switch {
		case it.Status == "untriaged" && currentMessageID != nil && it.SourceMessageID != nil && *it.SourceMessageID == *currentMessageID:
			return 0
		case it.OwnerBotID == nil:
			return 1
		case isDue(it.DueAt, now):
			return 2
		}
		return 3
	}
	slices.SortStableFunc(rows, func(a, b Item) int {
		return cmp.Or(cmp.Compare(rank(a), rank(b)), cmpTS(a.UpdatedAt, b.UpdatedAt), strings.Compare(a.ID, b.ID))
	})
	if len(rows) > limit {
		rows = rows[:limit]
	}
	return rows, c, nil
}

func StartupDigestSection(items []Item, counts Counts) *string {
	if len(items) == 0 {
		return nil
	}
	total := max(counts.Untriaged+counts.Following+counts.Clarifying, int64(len(items)))
	var out strings.Builder
	out.WriteString("\n\n## 目前待你處理的帳本項目\n")
	for _, it := range items {
		stage := "待釐清"
		switch it.Status {
		case "untriaged":
			stage = "待分流"
		case "following":
			stage = "待跟進"
		}
		owner := ""
		if it.OwnerBotID == nil {
			owner = "，待認領"
		}
		fmt.Fprintf(&out, "- L%d｜%s｜%s%s｜v%d\n", it.CodeNo, strings.ReplaceAll(it.Title, "\n", " "), stage, owner, it.Version)
	}
	if total > int64(len(items)) {
		fmt.Fprintf(&out, "…另 %d 件，用 `agm ledger list` 看全部\n", total-int64(len(items)))
	}
	out.WriteString("用 `agm ledger claim|update … --expect-version <v>` 處理；版本可能已變，動手前先 `agm ledger list`。")
	s := out.String()
	return &s
}

func StartupDigestFor(ctx context.Context, q Querier, projectID, botID string) (*string, error) {
	items, counts, err := QueryActionableForActor(ctx, q, projectID, botID, nil, StartupDigestLimit)
	if err != nil {
		return nil, err
	}
	return StartupDigestSection(items, counts), nil
}

func TopManager(ctx context.Context, q Querier, projectID string) (*string, error) {
	var id string
	found, err := queryOne(ctx, q, sqlTopManager, []any{projectID}, db.StrictDests(&id)...)
	if err != nil || !found {
		return nil, err
	}
	return &id, nil
}
