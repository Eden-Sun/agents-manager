package db

import "context"

func BlockedChildRuns(ctx context.Context, q CoreConn) ([]Run, error) {
	return queryRecords[Run](ctx, q, "SELECT "+columnsOf[Run]("r")+` FROM runs r JOIN bots b ON b.id = r.bot_id
		WHERE r.state IN ('starting','running','stopping') AND r.agent_status = 'blocked'
		  AND b.managed_by = 'child' AND b.deleted_at IS NULL AND TRIM(COALESCE(b.parent_bot_id, '')) <> ''`)
}
