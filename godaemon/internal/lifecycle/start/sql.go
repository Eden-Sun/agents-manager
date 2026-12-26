package start

const (
	sqlBotHost            = `SELECT p.host FROM bots b JOIN projects p ON p.id=b.project_id WHERE b.id=?`
	sqlKindDisabled       = `SELECT disabled FROM kind_prefs WHERE host=? AND kind=?`
	sqlInsertRun          = `INSERT INTO runs (id, bot_id, state, agent_status, herdr_session, runtime_identity, runtime_role_policy, launch_rev, launch_model, started_at, host, host_generation) VALUES (?,?,'starting','unknown',?,?,?,?,?,?,?,?)`
	sqlOtherGrokBotsInCwd = `SELECT COUNT(*) FROM bots b JOIN projects p ON p.id = b.project_id
          WHERE b.kind = 'grok' AND b.id <> ? AND p.host = ?
            AND RTRIM(COALESCE(NULLIF(TRIM(b.cwd), ''), p.path), '/') = RTRIM(?, '/')`
	sqlSaidCount          = `SELECT COUNT(*) FROM messages WHERE conversation_id = ? AND role IN ('user','assistant')`
	sqlOverrideTranscript = `SELECT transcript_path FROM runs WHERE bot_id = ? AND native_session_id = ? AND transcript_path IS NOT NULL
              ORDER BY started_at DESC, rowid DESC LIMIT 1`
	sqlUnsettledFork = `SELECT session_id, source_bot_id FROM fork_ops
          WHERE target_bot_id = ? AND state IN ('created','started') AND session_id != ''
            AND NOT EXISTS (SELECT 1 FROM runs WHERE bot_id = ? AND native_session_id IS NOT NULL AND native_session_id != '')
          ORDER BY created_at DESC LIMIT 1`
	sqlFirstContact = `SELECT (SELECT COUNT(*) FROM runs WHERE bot_id = ? AND id <> ?)
              + (SELECT COUNT(*) FROM messages WHERE conversation_id = ? AND role IN ('user','assistant'))`
	sqlInsertContextLost = `INSERT INTO context_lost_notices (id, bot_id, native_session_id, message_id, created_at, retired_at)
         VALUES (?, ?, ?, ?, ?, NULL)`
	sqlContextLostNotes = `SELECT id, message_id FROM context_lost_notices
          WHERE bot_id = ? AND native_session_id = ? AND retired_at IS NULL`
	sqlRetireNotice          = `UPDATE context_lost_notices SET retired_at = ? WHERE id = ? AND retired_at IS NULL`
	sqlDeleteMessage         = `DELETE FROM messages WHERE id = ?`
	sqlForkSource            = `SELECT b.id, b.name, p.label FROM fork_ops f JOIN bots b ON b.id=f.source_bot_id JOIN projects p ON p.id=b.project_id WHERE f.target_bot_id=? ORDER BY f.created_at DESC LIMIT 1`
	sqlForkConfigSource      = `SELECT b.id, b.name, p.label FROM bots b JOIN projects p ON p.id=b.project_id WHERE b.id=?`
	sqlSourceAgent           = `SELECT agent_name FROM runs WHERE bot_id=? AND agent_name IS NOT NULL ORDER BY rowid DESC LIMIT 1`
	sqlSourceChildren        = `SELECT r.agent_name FROM bots b JOIN runs r ON r.rowid=(SELECT r2.rowid FROM runs r2 WHERE r2.bot_id=b.id AND r2.agent_name IS NOT NULL ORDER BY r2.rowid DESC LIMIT 1) WHERE b.parent_bot_id=? AND b.deleted_at IS NULL ORDER BY r.agent_name`
	sqlStoreCLIVersion       = `UPDATE runs SET cli_version = ? WHERE id = ?`
	sqlDaemonURLInjected     = `UPDATE runs SET daemon_url_injected=? WHERE id=?`
	sqlPolicyRev             = `UPDATE runs SET policy_rev = ? WHERE id = ?`
	sqlCodexInstantInterrupt = `UPDATE runs SET codex_instant_interrupt = ? WHERE id = ?`
	sqlAgySendNow            = `UPDATE runs SET agy_send_now = ? WHERE id = ?`
	sqlForkSourceTranscript  = `SELECT transcript_path FROM runs WHERE bot_id = ? AND native_session_id = ? AND transcript_path IS NOT NULL AND transcript_path != ''
                  ORDER BY started_at DESC, rowid DESC LIMIT 1`
	sqlResumeSessionID  = `UPDATE runs SET resume_session_id = ? WHERE id = ?`
	sqlNativeSessionID  = `UPDATE runs SET native_session_id = ? WHERE id = ?`
	sqlProjectWorkspace = `UPDATE projects SET workspace_id = ? WHERE id = ?`
	sqlRunPane          = `UPDATE runs SET workspace_id = ?, pane_id = ?, tab_id = ? WHERE id = ?`
	sqlRunAgentName     = `UPDATE runs SET agent_name = ? WHERE id = ?`
	sqlRunRuntime       = `UPDATE runs SET runtime_model = ?, runtime_effort = ?, runtime_fast = ? WHERE id = ?`
	sqlReattachOldRun   = `SELECT * FROM runs WHERE bot_id = ? AND terminal_id = ? AND id <> ? AND state NOT IN ('starting','running','stopping') ORDER BY rowid DESC LIMIT 1`
	sqlPaneBusy         = `SELECT COUNT(*) FROM runs WHERE pane_id = ? AND id <> ? AND state IN ('starting','running','stopping')`
	sqlReattachBind     = `UPDATE runs SET workspace_id = ?, pane_id = ?, tab_id = ?, terminal_id = ?, native_session_id = ?, agent_name = ?,
            adopted = 1, resume_session_id = NULL, resume_outcome = 'verified'
          WHERE id = ? AND state = 'starting'`
	sqlCodexForkSession = `UPDATE runs SET native_session_id = COALESCE(native_session_id, ?) WHERE id = ?`
	sqlInsertChildRun   = `INSERT INTO runs (id, bot_id, state, agent_status, workspace_id, pane_id, tab_id, adopted, agent_name, herdr_session, resume_session_id, started_at)
         VALUES (?,?,'starting','unknown',?,?,?,1,?,?,?,?)`
	sqlChildReadyStatus  = `UPDATE runs SET agent_status = ? WHERE id = ? AND agent_status = 'unknown'`
	sqlTurnByRequest     = `SELECT * FROM turns WHERE conversation_id=? AND client_request_id=?`
	sqlInsertWaitingTurn = `INSERT INTO turns (id, conversation_id, run_id, origin, status, delivery, client_request_id, queue_class, created_at, prompt_text, awaits_start)
         VALUES (?,?,NULL,'web','queued','pending',?,?,?, ?,1)`
	sqlInsertUserMessage = `INSERT INTO messages (id, conversation_id, turn_id, role, content, source, relay_from, relay_unverified, relay_auth, reply_quote_json, created_at) VALUES (?,?,?,'user',?,'web',?,?,?,?,?)`
	sqlWaitingExists     = `SELECT EXISTS (SELECT 1 FROM turns t JOIN conversations c ON c.id=t.conversation_id
          WHERE c.bot_id=? AND t.status='queued' AND t.awaits_start=1 AND {})`
	sqlWaitingTurns = `SELECT t.id FROM turns t JOIN conversations c ON c.id = t.conversation_id
          WHERE c.bot_id = ? AND t.status = 'queued' AND t.awaits_start = 1 ORDER BY t.created_at, t.id`
	sqlStartErrorKeepFirst = `UPDATE turns SET start_error=? WHERE id=? AND status='queued' AND start_error IS NULL`
	sqlStartErrorReplace   = `UPDATE turns SET start_error=? WHERE id=? AND status='queued' AND start_error IS NOT ?`
	sqlWithdrawWaiting     = `SELECT t.id FROM turns t JOIN conversations c ON c.id = t.conversation_id
          WHERE c.bot_id = ? AND t.status = 'queued' AND t.awaits_start = 1`
	sqlSenderMayWithdraw = `SELECT COUNT(*) FROM turns t JOIN messages m ON m.turn_id = t.id AND m.role = 'user' WHERE t.id = ? AND t.status = 'queued' AND m.relay_from = ? AND m.relay_unverified = 0`
	sqlTurnBot           = `SELECT c.bot_id FROM turns t JOIN conversations c ON c.id = t.conversation_id WHERE t.id=?`
	sqlWithdrawTurnRow   = `SELECT status, awaits_start, awaits_idle, origin, queue_class FROM turns WHERE id=?`
	sqlWithdrawMessage   = `SELECT content, attachments_json FROM messages WHERE turn_id=? AND role='user' ORDER BY created_at, rowid LIMIT 1`
	sqlResumeWaitingBots = `SELECT DISTINCT c.bot_id FROM turns t JOIN conversations c ON c.id = t.conversation_id JOIN bots b ON b.id = c.bot_id
          WHERE t.status = 'queued' AND t.awaits_start = 1 AND b.deleted_at IS NULL
            AND NOT EXISTS (SELECT 1 FROM runs r WHERE r.bot_id = c.bot_id AND r.state IN ('starting','running','stopping'))
            AND NOT EXISTS (SELECT 1 FROM runs r WHERE r.bot_id = c.bot_id AND r.ended_at >= t.created_at AND r.up_at IS NOT NULL)
            AND {}`
	sqlLatestActiveSession = `SELECT native_session_id, transcript_path FROM runs
              WHERE bot_id = ? AND native_session_id IS NOT NULL ORDER BY started_at DESC, rowid DESC LIMIT 1`
	sqlLastNativeSession = `SELECT native_session_id, transcript_path FROM runs
          WHERE bot_id = ? AND ended_at IS NOT NULL AND native_session_id IS NOT NULL
          ORDER BY (transcript_path IS NULL), started_at DESC, rowid DESC LIMIT 1`
	sqlLatestNativeSessionID = `SELECT native_session_id FROM runs
          WHERE bot_id = ? AND native_session_id IS NOT NULL
          ORDER BY (transcript_path IS NULL), started_at DESC, rowid DESC LIMIT 1`
)
