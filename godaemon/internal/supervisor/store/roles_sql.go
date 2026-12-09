package store

const (
	selectRole = `SELECT * FROM supervisor_roles WHERE role=?`

	insertRoleDefault = `INSERT OR IGNORE INTO supervisor_roles (role, created_at, updated_at) VALUES (?, ?, ?)`

	setRoleEnv = `UPDATE supervisor_roles SET bot_id=?, project_id=?, cwd=?, updated_at=? WHERE role=?`

	setRoleRuntime = `UPDATE supervisor_roles SET identity=?, model=?, effort=?, updated_at=? WHERE role=?`

	setRoleDesiredRunning = `UPDATE supervisor_roles SET desired_running=?, watchdog_attempts=0, watchdog_next_at=NULL,
                watchdog_gave_up_at=NULL, watchdog_last_error=NULL, updated_at=? WHERE role=?`

	setRoleStatus = `UPDATE supervisor_roles
            SET status=?, status_detail=?, quota_reset_at=?, updated_at=?,
                waiting_since = CASE WHEN ? IN ('waiting_quota','needs_login') THEN COALESCE(waiting_since, ?) ELSE NULL END
          WHERE role=?`

	setRoleStatusDetail = `UPDATE supervisor_roles SET status_detail=?, updated_at=? WHERE role=?`

	setRoleWatchdog = `UPDATE supervisor_roles SET watchdog_attempts=?, watchdog_next_at=?,
                watchdog_last_error=COALESCE(?, CASE WHEN ? THEN NULL ELSE watchdog_last_error END),
                watchdog_gave_up_at=CASE WHEN ? THEN NULL ELSE watchdog_gave_up_at END, updated_at=?
          WHERE role=?`

	markRoleWatchdogGaveUp = `UPDATE supervisor_roles SET watchdog_gave_up_at=?, watchdog_last_error=?, updated_at=?
          WHERE role=? AND watchdog_gave_up_at IS NULL`

	setRoleNotifyNext = `UPDATE supervisor_roles SET notify_next_at=?, updated_at=? WHERE role=?`

	recordRoleWake = `UPDATE supervisor_roles SET wakes=wakes+1, events_delivered=events_delivered+?, last_wake_at=?,
                last_wake_reason=?, last_notify_at=?, notify_next_at=NULL, updated_at=? WHERE role=?`

	countRoleDuplicate = `UPDATE supervisor_roles SET duplicates=duplicates+1, updated_at=? WHERE role=?`

	countRoleMerged = `UPDATE supervisor_roles SET merged=merged+?, updated_at=? WHERE role=?`
)
