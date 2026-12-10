package db

import "context"

func LiveBots(ctx context.Context, q CoreConn) ([]Bot, error) {
	return queryRecords[Bot](ctx, q, "SELECT "+columnsOf[Bot]("")+" FROM bots WHERE deleted_at IS NULL ORDER BY position, created_at")
}

func LiveProjects(ctx context.Context, q CoreConn) ([]Project, error) {
	return queryRecords[Project](ctx, q, "SELECT "+columnsOf[Project]("")+" FROM projects WHERE deleted_at IS NULL ORDER BY position, created_at")
}
