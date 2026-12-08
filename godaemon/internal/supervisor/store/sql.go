package store

const (
	selectSupervisor = `SELECT * FROM supervisors WHERE id=?`

	insertSupervisorDefault = `INSERT OR IGNORE INTO supervisors (id, identity, effort, active_model, created_at, updated_at)
         VALUES (?, 'cc0', 'low', 'fable', ?, ?)`

	setEnv = `UPDATE supervisors SET bot_id=?, project_id=?, cwd=?, updated_at=? WHERE id=?`

	setStatus = `UPDATE supervisors SET status=?, status_detail=?, updated_at=? WHERE id=?`

	setStatusDetail = `UPDATE supervisors SET status_detail=?, updated_at=? WHERE id=?`

	setDesiredRunning = `UPDATE supervisors SET desired_running=?, watchdog_attempts=0, watchdog_next_at=NULL,
           watchdog_gave_up_at=NULL, watchdog_last_error=NULL, updated_at=? WHERE id=?`

	setWatchdog = `UPDATE supervisors SET watchdog_attempts=?, watchdog_next_at=?,
           watchdog_gave_up_at=CASE WHEN ? THEN NULL ELSE watchdog_gave_up_at END,
           watchdog_last_error=CASE WHEN ? THEN NULL ELSE watchdog_last_error END,
           updated_at=? WHERE id=?`

	markWatchdogGaveUp = `UPDATE supervisors SET watchdog_gave_up_at=?, watchdog_last_error=?, updated_at=?
          WHERE id=? AND watchdog_gave_up_at IS NULL`

	setLastNotify = `UPDATE supervisors SET last_notify_at=?, updated_at=? WHERE id=?`

	setPersona = `UPDATE supervisors
            SET persona_text=?, persona_hash=?, persona_source=?, persona_updated_at=?,
                persona_seed_hash=COALESCE(?, persona_seed_hash), persona_version=persona_version+1, updated_at=?
          WHERE id=?`

	selectPersonaVersion = `SELECT persona_version FROM supervisors WHERE id=?`

	seedPersonaFrom = `UPDATE supervisors
            SET persona_text=?, persona_hash=?, persona_source=?, persona_updated_at=?,
                persona_seed_hash=?, persona_version=persona_version+1, updated_at=?
          WHERE id=? AND (persona_text IS NULL OR persona_text='')`

	setActiveModel = `UPDATE supervisors SET active_model=?, generation=generation+1, fallback_tries=fallback_tries+1,
           cooldown_until=?, updated_at=? WHERE id=?`

	selectGeneration = `SELECT generation FROM supervisors WHERE id=?`

	bumpGeneration = `UPDATE supervisors SET generation=generation+1, updated_at=? WHERE id=?`

	clearFallbackBudget = `UPDATE supervisors SET fallback_tries=0, cooldown_until=NULL, updated_at=? WHERE id=?`

	setQuotaReset = `UPDATE supervisors SET quota_reset_at=?, updated_at=? WHERE id=?`

	setSummary = `UPDATE supervisors SET summary=?, summary_version=summary_version+1, updated_at=? WHERE id=? RETURNING summary_version`

	insertHandoffNote = `INSERT INTO supervisor_notes (id, supervisor_id, kind, body, version, created_at) VALUES (?,?,?,?,?,?)`

	pruneHandoffNotes = `DELETE FROM supervisor_notes WHERE supervisor_id=? AND kind='handoff' AND rowid NOT IN
           (SELECT rowid FROM supervisor_notes WHERE supervisor_id=? AND kind='handoff' ORDER BY version DESC, rowid DESC LIMIT ?)`
)

const (
	selectRequestByKey = `SELECT id FROM supervisor_requests WHERE supervisor_id=? AND source_key=?`

	insertRequest = `INSERT INTO supervisor_requests (id, supervisor_id, source, source_key, text, status, created_at)
         VALUES (?,?,?,?,?,'open',?)`

	listRequests = `SELECT id, source, source_key, text, status, created_at FROM supervisor_requests
          WHERE supervisor_id=? ORDER BY created_at DESC LIMIT ?`

	insertAssignmentLinked = `INSERT INTO supervisor_assignments
           (id, supervisor_id, request_id, target_bot_id, client_request_id, text, status, attempts,
            ownership_json, follow_up_of, expects_review, review_role, created_at, updated_at)
         VALUES (?,?,?,?,?,?, 'queued', 0, ?, ?, ?, ?, ?, ?)`

	setTurnError = `UPDATE supervisor_assignments SET turn_error = ? WHERE id = ?`

	listAssignmentsPage = `SELECT * FROM supervisor_assignments
          WHERE supervisor_id=?1 {}
            AND (?2 IS NULL OR created_at < ?2 OR (created_at=?2 AND id < ?3))
          ORDER BY created_at DESC, id DESC LIMIT ?4`

	openAssignments = `SELECT * FROM supervisor_assignments WHERE supervisor_id=? AND status IN ('queued','delivered','unknown')
          ORDER BY created_at ASC, rowid ASC`
)
