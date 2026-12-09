package store

const (
	selectLease          = `SELECT * FROM supervisor_leases WHERE resource=?`
	insertLeaseIfMissing = `INSERT OR IGNORE INTO supervisor_leases (resource, fence, released_at) VALUES (?, 0, ?)`
	staleLeaseApproval   = `SELECT approval_id FROM supervisor_leases WHERE resource=? AND released_at IS NULL AND expires_at IS NOT NULL AND {expires_sql} <= ?`
	acquireLeaseSQL      = `UPDATE supervisor_leases SET owner=?, approval_id=?, target_commit=?, fence=fence+1, acquired_at=?, expires_at=?, released_at=NULL, lease_token=?, detail_json=? WHERE resource=? AND (released_at IS NOT NULL OR expires_at IS NULL OR {expires_sql} <= ?){quiet}`
	releaseLeaseSQL      = `UPDATE supervisor_leases SET released_at=? WHERE resource=? AND owner=? AND fence=? AND released_at IS NULL`
	forceReleaseLeaseSQL = `UPDATE supervisor_leases SET released_at=? WHERE resource=? AND fence=? AND released_at IS NULL`
	clearRestartHoldsSQL = `UPDATE supervisor_assignments SET next_attempt_at=NULL, error=NULL, conflict_since=NULL, updated_at=? WHERE status='queued' AND error LIKE 'restart window held until %'`
)

const (
	selectLeaseToken = `SELECT lease_token FROM supervisor_leases WHERE resource=?`
	renewLeaseSQL    = `UPDATE supervisor_leases SET expires_at=? WHERE resource=? AND owner=? AND fence=? AND released_at IS NULL AND {held_until} > ?`
)

const dueForTemplate = `SELECT * FROM supervisor_inbox WHERE supervisor_id=?2 AND state='pending' AND {owned}
           AND (notify_next_at IS NULL OR {next_at} <= ?3) AND {cap}
         ORDER BY created_at ASC, rowid ASC`
