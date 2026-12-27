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
