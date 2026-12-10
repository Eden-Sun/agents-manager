package admin

const (
	sqlSiteRowIncludingDeleted = `SELECT r.workspace, p.host
         FROM shared_bots r
         JOIN bots b ON b.id = r.bot_id
         JOIN projects p ON p.id = b.project_id
         WHERE r.bot_id = ?`
	sqlSiteRowLive = `SELECT r.workspace, p.host
         FROM shared_bots r
         JOIN bots b ON b.id = r.bot_id AND b.deleted_at IS NULL
         JOIN projects p ON p.id = b.project_id AND p.deleted_at IS NULL
         WHERE r.bot_id = ?`
	sqlShareOutboxes = `SELECT r.bot_id, p.host FROM shared_bots r JOIN bots b ON b.id = r.bot_id AND b.deleted_at IS NULL
           JOIN projects p ON p.id = b.project_id AND p.deleted_at IS NULL`
	sqlProjectHasLiveShareBot = `SELECT r.bot_id FROM shared_bots r JOIN bots b ON b.id = r.bot_id AND b.deleted_at IS NULL WHERE b.project_id = ? LIMIT 1`
	sqlProjectRestrictedBots  = `SELECT r.bot_id FROM shared_bots r JOIN bots b ON b.id = r.bot_id WHERE b.project_id = ?`
	sqlSetBotCwd              = `UPDATE bots SET cwd = ? WHERE id = ?`
)
