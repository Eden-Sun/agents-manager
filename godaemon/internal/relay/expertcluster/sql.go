package expertcluster

import "github.com/Eden-Sun/agents-manager/godaemon/internal/kinds"

const (
	sqlLiveBotIDs        = "SELECT id FROM bots WHERE deleted_at IS NULL ORDER BY position, created_at"
	sqlDispatchableHead  = "SELECT id FROM bots WHERE project_id=? AND role='executor' AND kind NOT IN "
	sqlDispatchableTail  = " AND parent_bot_id IS NULL AND deleted_at IS NULL"
	sqlDispatchable      = sqlDispatchableHead + kinds.APISQLList + sqlDispatchableTail
	sqlMemberBusy        = "SELECT EXISTS(SELECT 1 FROM turns t JOIN conversations c ON c.id=t.conversation_id WHERE c.bot_id=? AND t.status IN ('queued','in_flight'))"
	sqlRequestGone       = "UPDATE relay_requests SET state='failed',error=?,alerted_at=NULL WHERE id=? AND state='pending' AND to_turn_id IS NULL"
	sqlRequestRow        = "SELECT from_bot_id,track,cluster_key FROM relay_requests WHERE id=?"
	sqlMoveRequestTarget = "UPDATE OR IGNORE relay_requests SET to_bot_id=?,attempts=0,error=NULL WHERE id=? AND state='pending' AND to_turn_id IS NULL AND to_bot_id=? AND NOT EXISTS(SELECT 1 FROM turns t JOIN conversations cv ON cv.id=t.conversation_id WHERE cv.bot_id=? AND t.client_request_id='relay-request:'||relay_requests.id)"
	sqlRequestTargetRow  = "SELECT to_bot_id,state FROM relay_requests WHERE id=?"
	sqlRequestTurnExists = "SELECT EXISTS(SELECT 1 FROM turns t JOIN conversations c ON c.id=t.conversation_id WHERE c.bot_id=? AND t.client_request_id='relay-request:'||?)"
)
