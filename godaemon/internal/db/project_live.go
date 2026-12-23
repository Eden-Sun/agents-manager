package db

import "context"

func LiveBotsOfProject(ctx context.Context, q CoreConn, projectID string) ([]Bot, error) {
	return queryRecords[Bot](ctx, q, "SELECT "+columnsOf[Bot]("")+" FROM bots WHERE project_id = ? AND deleted_at IS NULL ORDER BY position, created_at", projectID)
}

func ActiveRunsOfProject(ctx context.Context, q CoreConn, projectID string) ([]Run, error) {
	return queryRecords[Run](ctx, q, "SELECT "+columnsOf[Run]("r")+" FROM runs r JOIN bots b ON b.id = r.bot_id WHERE b.project_id = ? AND b.deleted_at IS NULL AND r.state IN ('starting','running','stopping')", projectID)
}
