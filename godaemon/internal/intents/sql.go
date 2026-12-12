package intents

const (
	sqlGet            = "SELECT * FROM intents WHERE id = ?"
	sqlOpenRestart    = "SELECT * FROM intents WHERE kind='restart' AND subject_id=? AND status IN ('pending','running')"
	sqlRefreshRestart = `UPDATE intents SET host=?, payload_json=?, updated_at=?, expires_at=?
                 WHERE id=? AND status='running' AND owner_boot=?`
	sqlSupersede = `UPDATE intents SET status='abandoned', last_error='superseded by a new explicit restart', updated_at=?
                 WHERE id=? AND status IN ('pending','running')`
	sqlInsertPending = `INSERT INTO intents (id, kind, subject_id, host, payload_json, status, created_at, updated_at, expires_at)
         VALUES (?,?,?,?,?,'pending',?,?,?)`
	sqlInsertDone = `INSERT INTO intents (id, kind, subject_id, host, payload_json, status, created_at, updated_at, expires_at)
         VALUES (?,?,?,?,?,'done',?,?,?)`
	sqlClaim = `UPDATE intents SET status = 'running', owner_boot = ?1, attempts = attempts + 1, updated_at = ?2
         WHERE id = ?3 AND (status = 'pending' OR (status = 'running' AND COALESCE(owner_boot, '') <> ?1))`
	sqlClaimPromoteRecovery = `UPDATE intents SET status = 'running', owner_boot = ?1, updated_at = ?2,
         expires_at = CASE WHEN julianday(expires_at) > julianday(?4) THEN expires_at ELSE ?4 END
         WHERE id = ?3 AND kind = 'promote' AND status IN ('pending','running')`
	sqlRecordPromoteRecoveryFailure = `UPDATE intents SET attempts = attempts + 1, last_error = ?, updated_at = ?,
         status = CASE WHEN attempts + 1 >= ? THEN 'failed' ELSE 'pending' END
         WHERE id = ? AND kind = 'promote' AND status = 'running' AND owner_boot = ? RETURNING *`
	sqlOpenID        = "SELECT id FROM intents WHERE kind = ? AND subject_id = ? AND status IN ('pending','running')"
	sqlInsertClaimed = `INSERT INTO intents (id, kind, subject_id, host, payload_json, status, owner_boot, attempts, created_at, updated_at, expires_at)
                 VALUES (?,?,?,?,?,'running',?,1,?,?,?)`
	sqlFinish          = "UPDATE intents SET status = ?, last_error = COALESCE(?, last_error), updated_at = ? WHERE id = ? AND status IN ('pending','running')"
	sqlFail            = "UPDATE intents SET status = 'failed', last_error = ?, updated_at = ? WHERE id = ? AND status IN ('pending','running')"
	sqlAttempts        = "SELECT attempts FROM intents WHERE id = ?"
	sqlRequeue         = "UPDATE intents SET status = 'pending', last_error = ?, updated_at = ? WHERE id = ? AND status = 'running'"
	sqlRequeueOwned    = "UPDATE intents SET status = 'pending', last_error = ?, updated_at = ? WHERE id = ? AND status = 'running' AND owner_boot = ?"
	sqlOpen            = "SELECT * FROM intents WHERE status IN ('pending','running') ORDER BY created_at"
	sqlSweepEndedTmpl  = "DELETE FROM intents WHERE status IN ('done','abandoned') AND {ts} <= ?"
	sqlSweepFailedTmpl = "DELETE FROM intents WHERE status = 'failed' AND {ts} <= ?"
	sqlRecent          = "SELECT * FROM intents ORDER BY created_at DESC LIMIT ?"
	sqlOpenFor         = "SELECT * FROM intents WHERE kind = ? AND subject_id = ? AND status IN ('pending','running')"
)
