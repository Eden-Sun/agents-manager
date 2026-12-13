package hostcrud

import (
	"context"
	"database/sql"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
)

func DBLiveProjects(d *sql.DB) func(ctx context.Context) ([]Project, error) {
	return func(ctx context.Context) ([]Project, error) {
		rows, err := d.QueryContext(ctx, `SELECT id, label, host FROM projects WHERE deleted_at IS NULL ORDER BY position, created_at`)
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		var out []Project
		for rows.Next() {
			var id string
			var p Project
			if err := rows.Scan(db.StrictDests(&id, &p.Label, &p.Host)...); err != nil {
				return nil, err
			}
			p.ID = &id
			out = append(out, p)
		}
		return out, rows.Err()
	}
}

func DBBotsNeedingCleanup(d *sql.DB, isShared func(ctx context.Context, host string) bool) func(ctx context.Context, host string) ([]string, error) {
	return func(ctx context.Context, host string) ([]string, error) {
		requirePurge := int64(1)
		if isShared != nil && isShared(ctx, host) {
			requirePurge = 0
		}
		rows, err := d.QueryContext(ctx, `SELECT DISTINCT b.id FROM bots b
           JOIN projects p ON p.id = b.project_id
           LEFT JOIN remote_bot_dir_purges rp ON rp.bot_id = b.id
         WHERE (p.host = ?1 OR (?2 = 1 AND rp.host = ?1 AND rp.purged_at IS NULL))
           AND (
             (b.deleted_at IS NULL AND p.host = ?1)
             OR EXISTS (SELECT 1 FROM runs r WHERE r.bot_id = b.id AND r.state IN ('starting','running','stopping'))
             OR (?2 = 1 AND b.deleted_at IS NOT NULL AND (rp.bot_id IS NULL OR rp.purged_at IS NULL) AND (rp.bot_id IS NULL OR rp.host = ?1))
           )
         ORDER BY b.id`, host, requirePurge)
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		out := []string{}
		for rows.Next() {
			var id string
			if err := rows.Scan(db.StrictDests(&id)...); err != nil {
				return nil, err
			}
			out = append(out, id)
		}
		return out, rows.Err()
	}
}
