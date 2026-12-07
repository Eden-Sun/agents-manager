package projects

import (
	"context"
	"database/sql"
	"errors"
)

type projectRow struct {
	host      string
	deletedAt sql.NullString
}

func findProject(ctx context.Context, db *sql.DB, id string) (projectRow, bool, error) {
	var p projectRow
	err := db.QueryRowContext(ctx, "SELECT host, deleted_at FROM projects WHERE id = ?", id).Scan(&p.host, &p.deletedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return projectRow{}, false, nil
	}
	if err != nil {
		return projectRow{}, false, err
	}
	return p, true, nil
}

func liveProject(ctx context.Context, db *sql.DB, id string) (projectRow, *apiError) {
	p, ok, err := findProject(ctx, db, id)
	if err != nil {
		return projectRow{}, dbError(err)
	}
	if !ok || p.deletedAt.Valid {
		return projectRow{}, notFound("project")
	}
	return p, nil
}

func init() {
	register("/api/projects/{id}/deleted-bots", userOnly, deletedBots)
	register("/api/projects/{id}/panes", userOnly, panesForProject)
	register("/api/projects/{id}/lineage", userOrProxiedBot, lineageList)
	register("/api/projects/{id}/lineage/stats", userOrProxiedBot, lineageStats)
	register("/api/projects/{id}/schedules", userOrProxiedBot, schedulesForProject)
}
