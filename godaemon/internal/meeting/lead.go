package meeting

import (
	"context"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
)

const sqlLead = `SELECT b.id FROM bots b JOIN projects p ON p.id = b.project_id
 WHERE b.project_id = ? AND p.deleted_at IS NULL AND b.deleted_at IS NULL AND b.managed_by = 'user' AND b.parent_bot_id IS NULL
   AND ((p.mode = 'expert' AND b.role = 'manager') OR (p.mode = 'parent_child' AND b.is_primary = 1))
 ORDER BY CASE WHEN p.mode = 'expert' THEN 0 ELSE b.primary_position = 0 END,
          CASE WHEN p.mode = 'expert' THEN 0 ELSE b.primary_position END, b.created_at, b.id LIMIT 1`

const sqlEntryExpert = `SELECT 1 FROM bots b JOIN projects p ON p.id = b.project_id
 WHERE b.id = ? AND b.project_id = ? AND p.mode = 'expert' AND p.deleted_at IS NULL AND b.deleted_at IS NULL
   AND b.managed_by = 'user' AND b.parent_bot_id IS NULL AND b.role IN ('manager', 'specialist') LIMIT 1`

func IsEntry(ctx context.Context, q db.CoreConn, project, bot string) (bool, error) {
	if project == "" || bot == "" {
		return false, nil
	}
	rows, err := q.QueryContext(ctx, `SELECT mode FROM projects WHERE id = ? AND deleted_at IS NULL`, project)
	if err != nil {
		return false, err
	}
	mode := ""
	found := rows.Next()
	if found {
		err = rows.Scan(db.StrictDests(&mode)...)
	}
	closeErr := rows.Close()
	if err != nil {
		return false, err
	}
	if closeErr != nil {
		return false, closeErr
	}
	if !found {
		return false, rows.Err()
	}
	if mode != "expert" {
		lead, err := Lead(ctx, q, project)
		return lead != "" && lead == bot, err
	}
	erows, err := q.QueryContext(ctx, sqlEntryExpert, bot, project)
	if err != nil {
		return false, err
	}
	defer erows.Close()
	return erows.Next(), erows.Err()
}

func Lead(ctx context.Context, q db.CoreConn, project string) (string, error) {
	rows, err := q.QueryContext(ctx, sqlLead, project)
	if err != nil {
		return "", err
	}
	defer rows.Close()
	id := ""
	if rows.Next() {
		if err := rows.Scan(db.StrictDests(&id)...); err != nil {
			return "", err
		}
	}
	return id, rows.Err()
}
