package store

const (
	selectApprovalByID      = `SELECT * FROM supervisor_approvals WHERE id=?`
	selectApprovalByRequest = `SELECT * FROM supervisor_approvals WHERE supervisor_id=? AND client_request_id=?`
	selectApprovalPrincipal = `SELECT body FROM supervisor_notes WHERE id=? AND supervisor_id=? AND kind='approval_principal'`
	selectSupersedeTarget   = `SELECT id FROM supervisor_approvals WHERE supervisor_id=? AND requester=? AND purpose=? AND status='pending' ORDER BY rowid DESC LIMIT 1`
	supersedeApproval       = `UPDATE supervisor_approvals SET status='superseded', updated_at=? WHERE id=? AND status=?`
	insertApprovalNote      = `INSERT INTO supervisor_notes (id, supervisor_id, kind, body, version, created_at) VALUES (?,?,?,?,1,?)`
	handleApprovalInbox     = `UPDATE supervisor_inbox SET state='handled', acked_by='daemon', updated_at=? WHERE supervisor_id=? AND event_key=? AND state!='handled'`
	insertApprovalRow       = `INSERT INTO supervisor_approvals (id, supervisor_id, requester, requester_unverified, purpose, scope, target_commit, status, expires_at, client_request_id, request_reason, wait_since, created_at, updated_at) VALUES (?,?,?,?,?,?,?, 'pending', ?, ?, ?, ?, ?, ?)`
	insertApprovalPrincipal = `INSERT INTO supervisor_notes (id,supervisor_id,kind,body,version,created_at) VALUES (?,?,'approval_principal',?,1,?)`
	decideApprovalFromSQL   = `UPDATE supervisor_approvals SET status=?, decided_by=CASE WHEN ? THEN decided_by ELSE ? END, decided_at=CASE WHEN ? THEN decided_at ELSE ? END, reason=COALESCE(?, reason), expires_at=COALESCE(?, expires_at), updated_at=? WHERE id=? AND status=?`
	oldestLiveWindowSQL     = `SELECT * FROM supervisor_approvals WHERE supervisor_id=?3 AND status='approved' AND purpose IN ('rebuild','restart') AND decided_at IS NOT NULL AND (({expires_at} > ?1 AND expires_at IS NOT NULL) OR (expires_at IS NULL AND {decided} > ?2)) ORDER BY MIN(COALESCE(wait_since, decided_at), decided_at) LIMIT 1`
)
