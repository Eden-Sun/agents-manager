package relay

import "github.com/Eden-Sun/agents-manager/godaemon/internal/db"

var (
	cdKeepWarm        = db.KeepWarmCridSQL("COALESCE(t.client_request_id,'')")
	cdBareCompact     = `(t.origin='external' AND COALESCE(t.prompt_text,'')='/compact' AND NOT EXISTS(SELECT 1 FROM messages cm WHERE cm.turn_id=t.id AND cm.role IN ('user','assistant')))`
	cdQuiet           = "(" + cdBareCompact + " OR " + cdKeepWarm + ")"
	cdSweepCandidates = `SELECT COALESCE((SELECT t.id FROM turns t JOIN conversations c ON c.id=t.conversation_id
                     WHERE c.bot_id=b.id AND t.status IN ('completed','completed_fallback','failed') AND t.completed_at IS NOT NULL
                     ORDER BY t.completed_at DESC,t.rowid DESC LIMIT 1),r.id), b.parent_bot_id
         FROM bots b JOIN runs r ON r.bot_id=b.id AND (r.state='running' OR (b.deleted_at IS NOT NULL AND r.rowid=(SELECT max(rowid) FROM runs WHERE bot_id=b.id) AND EXISTS(SELECT 1 FROM intents i WHERE i.kind='retire_child' AND i.subject_id=b.id AND json_extract(i.payload_json,'$.cause')='agent_missing')))
         WHERE b.managed_by='child' AND (b.deleted_at IS NULL OR EXISTS(SELECT 1 FROM intents i WHERE i.kind='retire_child' AND i.subject_id=b.id AND json_extract(i.payload_json,'$.cause')='agent_missing')) AND COALESCE(b.parent_bot_id,'')<>''
        `
	cdCoverRelayTarget = `INSERT INTO child_done_sources(child_id,turn_id,covered) SELECT ?,t.id,1 FROM relay_requests r JOIN turns t ON (t.id=r.to_turn_id OR t.client_request_id='relay-request:'||r.id) JOIN conversations c ON c.id=t.conversation_id AND c.bot_id=r.to_bot_id WHERE r.from_bot_id=? AND r.to_bot_id=? AND (r.state='notified' OR (r.state='failed' AND r.notified_at IS NOT NULL)) AND t.status IN ('completed','completed_fallback','failed') ON CONFLICT(child_id,turn_id) DO UPDATE SET covered=1 WHERE child_done_sources.batch IS NULL`
	cdCoverRelayNotice = `INSERT INTO child_done_sources(child_id,turn_id,covered) SELECT ?,t.id,1 FROM relay_requests r JOIN turns t ON t.id=r.notice_turn_id JOIN conversations c ON c.id=t.conversation_id AND c.bot_id=r.from_bot_id WHERE r.from_bot_id=? AND r.to_bot_id=? AND (r.state='notified' OR (r.state='failed' AND r.notified_at IS NOT NULL)) AND t.status IN ('completed','completed_fallback','failed') ON CONFLICT(child_id,turn_id) DO UPDATE SET covered=1 WHERE child_done_sources.batch IS NULL`
	cdCoverState       = `UPDATE child_done_state SET covered_rowid=(SELECT t.rowid FROM turns t JOIN conversations c ON c.id=t.conversation_id WHERE c.bot_id=? ORDER BY t.rowid DESC LIMIT 1), idle_turn_id=(SELECT t.id FROM turns t JOIN conversations c ON c.id=t.conversation_id WHERE c.bot_id=? ORDER BY t.rowid DESC LIMIT 1), idle_at=COALESCE(?,?), active=0, notified_at=?, notified_background=? WHERE child_id=? AND pending_turn_id IS NULL AND NOT EXISTS(SELECT 1 FROM child_done_sources s WHERE s.child_id=? AND s.covered=0) AND EXISTS(SELECT 1 FROM relay_requests r JOIN turns t ON (t.id=r.to_turn_id OR t.id=r.notice_turn_id) JOIN conversations c ON c.id=t.conversation_id WHERE ((r.from_bot_id=? AND r.to_bot_id=? AND t.id=r.to_turn_id) OR (r.from_bot_id=? AND r.to_bot_id=? AND t.id=r.notice_turn_id)) AND (r.state='notified' OR (r.state='failed' AND r.notified_at IS NOT NULL)) AND t.rowid=(SELECT max(t2.rowid) FROM turns t2 WHERE t2.conversation_id=c.id AND NOT ` + db.KeepWarmCridSQL("COALESCE(t2.client_request_id,'')") + `)) AND NOT EXISTS(SELECT 1 FROM turns t JOIN conversations c ON c.id=t.conversation_id WHERE c.bot_id=? AND t.status IN ('completed','completed_fallback','failed') AND t.rowid>child_done_state.covered_rowid AND NOT ` + cdKeepWarm + ` AND NOT EXISTS(SELECT 1 FROM child_done_sources s WHERE s.child_id=c.bot_id AND s.turn_id=t.id AND s.covered=1))`
	cdChild            = `SELECT b.id child_id, b.name child_name, b.parent_bot_id parent_id, b.kind, r.id run_id, r.agent_status_since status_since, b.deleted_at IS NOT NULL gone, b.cwd, r.agent_status last_status
         FROM bots b JOIN runs r ON r.bot_id=b.id AND (r.state='running' OR (b.deleted_at IS NOT NULL AND r.rowid=(SELECT max(rowid) FROM runs WHERE bot_id=b.id) AND EXISTS(SELECT 1 FROM intents i WHERE i.kind='retire_child' AND i.subject_id=b.id AND json_extract(i.payload_json,'$.cause')='agent_missing')))
         WHERE (r.id=? OR EXISTS(SELECT 1 FROM turns t JOIN conversations c ON c.id=t.conversation_id WHERE c.bot_id=b.id AND t.id=?))
           AND b.managed_by='child' AND (b.deleted_at IS NULL OR EXISTS(SELECT 1 FROM intents i WHERE i.kind='retire_child' AND i.subject_id=b.id AND json_extract(i.payload_json,'$.cause')='agent_missing')) AND COALESCE(b.parent_bot_id,'')<>''`
	cdInitState       = `INSERT OR IGNORE INTO child_done_state(child_id,idle_at,idle_turn_id,initialized_at) VALUES(?,?,?,?)`
	cdNoticeOnly      = `SELECT EXISTS(SELECT 1 FROM turns t JOIN conversations c ON c.id=t.conversation_id WHERE c.bot_id=? AND t.status IN ('completed','completed_fallback','failed') AND t.id=(SELECT t2.id FROM turns t2 WHERE t2.conversation_id=c.id AND t2.status IN ('completed','completed_fallback','failed') ORDER BY t2.completed_at DESC,t2.rowid DESC LIMIT 1) AND ((t.queue_class='daemon' AND t.client_request_id LIKE 'relay-result:%') OR ` + cdQuiet + `)) AND NOT EXISTS(SELECT 1 FROM turns t JOIN conversations c ON c.id=t.conversation_id JOIN child_done_state d ON d.child_id=c.bot_id WHERE c.bot_id=? AND t.status IN ('completed','completed_fallback','failed') AND NOT (t.queue_class='daemon' AND COALESCE(t.client_request_id,'') LIKE 'relay-result:%') AND NOT ` + cdQuiet + ` AND t.rowid>d.covered_rowid AND NOT EXISTS(SELECT 1 FROM child_done_sources s WHERE s.child_id=c.bot_id AND s.turn_id=t.id AND s.covered=1)) AND NOT EXISTS(SELECT 1 FROM child_done_state d WHERE d.child_id=? AND d.pending_turn_id IS NOT NULL) AND NOT EXISTS(SELECT 1 FROM child_done_sources s WHERE s.child_id=? AND s.covered=0)`
	cdSetActive       = `UPDATE child_done_state SET active=1 WHERE child_id=?`
	cdRunInflight     = `SELECT EXISTS(SELECT 1 FROM turns WHERE run_id=? AND status='in_flight')`
	cdIdle            = `SELECT EXISTS(SELECT 1 FROM runs r WHERE r.id=? AND r.state='running' AND r.agent_status IN ('idle','unknown') AND NOT EXISTS (SELECT 1 FROM turns t WHERE t.run_id=r.id AND t.status='in_flight'))`
	cdSourceTurnsTmpl = `SELECT t.rowid, t.id, t.completed_at, t.status, t.delivery,
        {} reply
        FROM turns t JOIN conversations c ON c.id=t.conversation_id WHERE c.bot_id=?
        AND t.status IN ('completed','completed_fallback','failed') AND t.completed_at IS NOT NULL
        AND NOT (t.queue_class='daemon' AND COALESCE(t.client_request_id,'') LIKE 'relay-result:%') AND NOT ` + cdQuiet + `
        AND NOT EXISTS(SELECT 1 FROM relay_requests rr WHERE rr.from_bot_id=? AND rr.to_bot_id=c.bot_id AND (rr.state<>'failed' OR rr.notified_at IS NOT NULL OR rr.alerted_at IS NULL OR rr.error LIKE 'notification delivery unconfirmed%') AND (rr.to_turn_id=t.id OR t.client_request_id='relay-request:'||rr.id))
        AND (t.rowid=(SELECT recent.rowid FROM turns recent WHERE recent.conversation_id=c.id AND recent.status IN ('completed','completed_fallback','failed') AND recent.completed_at IS NOT NULL ORDER BY recent.completed_at DESC,recent.rowid DESC LIMIT 1)
          OR NOT EXISTS(SELECT 1 FROM child_done_sources cs WHERE cs.child_id=c.bot_id AND cs.turn_id=t.id AND cs.covered=1))
        AND (julianday(t.completed_at)>=julianday((SELECT initialized_at FROM child_done_state WHERE child_id=c.bot_id),'-1 hour')
          OR (julianday(t.completed_at)>=julianday((SELECT initialized_at FROM child_done_state WHERE child_id=c.bot_id),'-7 days') AND NOT EXISTS
              (SELECT 1 FROM runs pr WHERE pr.bot_id=? AND julianday(pr.started_at)<=julianday(t.completed_at)
                 AND (pr.ended_at IS NULL OR julianday(pr.ended_at)>=julianday(t.completed_at)))))
        ORDER BY t.completed_at,t.rowid`
	cdHasPending     = `SELECT EXISTS(SELECT 1 FROM child_done_state WHERE child_id=? AND pending_turn_id IS NOT NULL)`
	cdLatestIsNotice = `SELECT EXISTS(SELECT 1 FROM turns t JOIN conversations c ON c.id=t.conversation_id WHERE c.bot_id=? AND t.status IN ('completed','completed_fallback','failed') AND t.id=(SELECT t2.id FROM turns t2 WHERE t2.conversation_id=c.id AND t2.status IN ('completed','completed_fallback','failed') ORDER BY t2.completed_at DESC,t2.rowid DESC LIMIT 1) AND ((t.queue_class='daemon' AND t.client_request_id LIKE 'relay-result:%') OR ` + cdQuiet + ` OR EXISTS(SELECT 1 FROM relay_requests r WHERE r.from_bot_id=? AND r.to_bot_id=c.bot_id AND (r.state<>'failed' OR r.notified_at IS NOT NULL OR r.alerted_at IS NULL OR r.error LIKE 'notification delivery unconfirmed%') AND (r.to_turn_id=t.id OR t.client_request_id='relay-request:'||r.id))))`
	cdLatestIsPing   = `SELECT EXISTS(SELECT 1 FROM turns t JOIN conversations c ON c.id=t.conversation_id WHERE c.bot_id=? AND t.id=(SELECT t2.id FROM turns t2 WHERE t2.conversation_id=c.id AND t2.status IN ('completed','completed_fallback','failed') ORDER BY t2.completed_at DESC,t2.rowid DESC LIMIT 1) AND ` + cdKeepWarm + `)`
	cdAddSource      = `INSERT OR IGNORE INTO child_done_sources(child_id,turn_id) VALUES(?,?)`
	cdSetIdle        = `UPDATE child_done_state SET idle_at=CASE WHEN active=1 OR idle_turn_id<>? OR (? IS NOT NULL AND ? > idle_at) THEN max(COALESCE(?,''),?) ELSE idle_at END, idle_turn_id=?, active=0 WHERE child_id=?`
	cdState          = `SELECT covered_rowid,covered_at,pending_turn_id,pending_rowid,pending_at,pending_idle_at,pending_background,notified_background,notified_at,idle_at FROM child_done_state WHERE child_id=?`
	cdLastNotice     = `SELECT client_request_id,status,delivery,COALESCE(completed_at,created_at),
            EXISTS(SELECT 1 FROM messages m WHERE m.turn_id=t.id AND m.role='system' AND m.content=?), COALESCE(delivered_at,created_at), delivery_verified
            FROM turns t WHERE conversation_id=? AND (client_request_id=? OR substr(client_request_id,1,length(?)+2)=?||':r')
            ORDER BY created_at DESC,rowid DESC LIMIT 1`
	cdCoverBatch    = `UPDATE child_done_sources SET covered=1 WHERE child_id=? AND batch=?`
	cdDelivered     = `UPDATE child_done_state SET notified_at=?,covered_rowid=pending_rowid,covered_at=pending_at,notified_background=pending_background,pending_turn_id=NULL,pending_rowid=NULL,pending_at=NULL,pending_idle_at=NULL,pending_background=NULL WHERE child_id=?`
	cdNewSources    = `SELECT EXISTS(SELECT 1 FROM child_done_sources WHERE child_id=? AND batch IS NULL AND covered=0)`
	cdClearPending  = `UPDATE child_done_state SET pending_turn_id=NULL,pending_rowid=NULL,pending_at=NULL,pending_background=NULL WHERE child_id=?`
	cdReleaseBatch  = `UPDATE child_done_sources SET batch=NULL WHERE child_id=? AND batch=? AND covered=0`
	cdUnassigned    = `SELECT turn_id FROM child_done_sources WHERE child_id=? AND batch IS NULL AND covered=0`
	cdGoneDelivered = `SELECT EXISTS(SELECT 1 FROM turns WHERE conversation_id=? AND (client_request_id=? OR substr(client_request_id,1,length(?)+2)=?||':r') AND delivery='ok' AND delivery_verified=1 AND status<>'queued')`
	cdBaseExists    = `SELECT EXISTS(SELECT 1 FROM turns WHERE conversation_id=? AND (client_request_id=? OR substr(client_request_id,1,length(?)+2)=?||':r'))`
	cdAssignBatch   = `UPDATE child_done_sources SET batch=? WHERE child_id=? AND batch IS NULL AND covered=0`
	cdSetPending    = `UPDATE child_done_state SET pending_turn_id=?,pending_rowid=?,pending_at=?,pending_idle_at=?,pending_background=? WHERE child_id=?`
	cdLastCRID      = `SELECT client_request_id FROM turns WHERE conversation_id=? AND (client_request_id=? OR substr(client_request_id,1,length(?)+2)=?||':r') ORDER BY created_at DESC,rowid DESC LIMIT 1`
	cdBotKind       = `SELECT kind FROM bots WHERE id=?`
	cdBatchTurns    = `SELECT turn_id FROM child_done_sources WHERE child_id=? AND batch=? AND covered=0`
	cdFailedRelay   = `SELECT EXISTS(SELECT 1 FROM relay_requests r WHERE r.from_bot_id=? AND r.to_bot_id=? AND r.state='failed' AND (r.to_turn_id=? OR EXISTS(SELECT 1 FROM turns rt WHERE rt.id=? AND rt.client_request_id='relay-request:'||r.id)))`
	cdSettleEmpty   = `UPDATE child_done_state SET notified_at=?,covered_rowid=pending_rowid,covered_at=pending_at,notified_background=0,pending_turn_id=NULL,pending_rowid=NULL,pending_at=NULL,pending_idle_at=NULL,pending_background=NULL WHERE child_id=?`
	cdLastTurn      = `SELECT t.id FROM turns t JOIN conversations c ON c.id=t.conversation_id WHERE c.bot_id=? ORDER BY t.rowid DESC LIMIT 1`
	cdSlotBusy      = `SELECT EXISTS(SELECT 1 FROM turns WHERE conversation_id=? AND status='queued' AND queue_class='daemon' AND client_request_id<>?)`
)
