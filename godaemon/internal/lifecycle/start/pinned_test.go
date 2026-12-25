package start

import (
	"crypto/sha256"
	"fmt"
	"testing"
)

func pinText(t *testing.T, name, got, wantHash string) {
	t.Helper()
	if h := fmt.Sprintf("%x", sha256.Sum256([]byte(got))); h != wantHash {
		t.Errorf("%s: sha256 %s (len %d), want %s", name, h, len(got), wantHash)
	}
}

func TestRoleTextsPinned(t *testing.T) {
	t.Parallel()
	pinText(t, "NoBgEndRule", NoBgEndRule, "45db23743b56eeef599b2b9501dad79d23c0b3fa4e00bc88a3bbf00698a61929")
	pinText(t, "managerRoleText", managerRoleText, "a5a1bf1128984fcfa60e66eda9502826d3cef2f027b8de1a84cc7c6c216e485a")
	pinText(t, "advisorRoleText", advisorRoleText, "756457c221015f84571ad4f00df99b85cd2628abb65c53aa12006820e12c6799")
	pinText(t, "deputyManagerText", deputyManagerText, "6f1af4ee37e059a01d02fd5e89eecbdec3c9e5baa00b2a30815ec9474f66d048")
	pinText(t, "deputySelfText", deputySelfText, "edf42d2bc5429327f5bc5a3ded931127a032c5c5f68fc8427cc95598cfde00b1")
	pinText(t, "specialistFormat", specialistFormat, "b48ef2bab9a3b7583c99daa2c1770f52feba35556e7dc4a4a585e62a9fc5dfad")
	pinText(t, "expertRoleFormat", expertRoleFormat, "b7bb9a033374894fc7077b7b742436170b46ccdffa7be5def3e9b85813584066")
}

func TestRemoteScriptsPinned(t *testing.T) {
	t.Parallel()
	pinText(t, "stage_plain", remoteStageScript("/o ld/'p", "/n$ew", "-k`ey", "n\"a.jsonl", nil), "ab6de899f788f26f0d0d1677a23f570d72ed5609e502404867810d714a553eb0")
	stem := "a'b $(x)"
	pinText(t, "stage_quoted", remoteStageScript("/o ld/'p", "/n$ew", "-k`ey", "n\"a.jsonl", &stem), "c7e365638478af9c38c40730e0f7e948e277841ced3d173af5cd9970df452e3d")
	pinText(t, "companion", remoteCompanionScript(stem), "99bc3282e3523d212f52a6252e2f9a05efa6ccda405d91e5f172e43ad23fda96")
}

var goSQL = map[string]string{
	"sqlBotHost":               sqlBotHost,
	"sqlKindDisabled":          sqlKindDisabled,
	"sqlInsertRun":             sqlInsertRun,
	"sqlOtherGrokBotsInCwd":    sqlOtherGrokBotsInCwd,
	"sqlSaidCount":             sqlSaidCount,
	"sqlOverrideTranscript":    sqlOverrideTranscript,
	"sqlUnsettledFork":         sqlUnsettledFork,
	"sqlFirstContact":          sqlFirstContact,
	"sqlInsertContextLost":     sqlInsertContextLost,
	"sqlContextLostNotes":      sqlContextLostNotes,
	"sqlRetireNotice":          sqlRetireNotice,
	"sqlDeleteMessage":         sqlDeleteMessage,
	"sqlForkSource":            sqlForkSource,
	"sqlSourceAgent":           sqlSourceAgent,
	"sqlSourceChildren":        sqlSourceChildren,
	"sqlStoreCLIVersion":       sqlStoreCLIVersion,
	"sqlDaemonURLInjected":     sqlDaemonURLInjected,
	"sqlPolicyRev":             sqlPolicyRev,
	"sqlCodexInstantInterrupt": sqlCodexInstantInterrupt,
	"sqlAgySendNow":            sqlAgySendNow,
	"sqlForkSourceTranscript":  sqlForkSourceTranscript,
	"sqlResumeSessionID":       sqlResumeSessionID,
	"sqlNativeSessionID":       sqlNativeSessionID,
	"sqlProjectWorkspace":      sqlProjectWorkspace,
	"sqlRunPane":               sqlRunPane,
	"sqlRunAgentName":          sqlRunAgentName,
	"sqlRunRuntime":            sqlRunRuntime,
	"sqlReattachOldRun":        sqlReattachOldRun,
	"sqlPaneBusy":              sqlPaneBusy,
	"sqlReattachBind":          sqlReattachBind,
	"sqlCodexForkSession":      sqlCodexForkSession,
	"sqlInsertChildRun":        sqlInsertChildRun,
	"sqlChildReadyStatus":      sqlChildReadyStatus,
	"sqlTurnByRequest":         sqlTurnByRequest,
	"sqlInsertWaitingTurn":     sqlInsertWaitingTurn,
	"sqlInsertUserMessage":     sqlInsertUserMessage,
	"sqlWaitingExists":         sqlWaitingExists,
	"sqlWaitingTurns":          sqlWaitingTurns,
	"sqlStartErrorKeepFirst":   sqlStartErrorKeepFirst,
	"sqlStartErrorReplace":     sqlStartErrorReplace,
	"sqlWithdrawWaiting":       sqlWithdrawWaiting,
	"sqlSenderMayWithdraw":     sqlSenderMayWithdraw,
	"sqlTurnBot":               sqlTurnBot,
	"sqlWithdrawTurnRow":       sqlWithdrawTurnRow,
	"sqlWithdrawMessage":       sqlWithdrawMessage,
	"sqlResumeWaitingBots":     sqlResumeWaitingBots,
	"sqlLatestActiveSession":   sqlLatestActiveSession,
	"sqlLastNativeSession":     sqlLastNativeSession,
	"sqlLatestNativeSessionID": sqlLatestNativeSessionID,
}

func TestStartSQLSetPinned(t *testing.T) {
	t.Parallel()
	want := map[string]bool{
		"DELETE FROM messages WHERE id = ?": true,
		"INSERT INTO context_lost_notices (id, bot_id, native_session_id, message_id, created_at, retired_at)\n         VALUES (?, ?, ?, ?, ?, NULL)":                                                                             true,
		"INSERT INTO messages (id, conversation_id, turn_id, role, content, source, relay_from, relay_unverified, relay_auth, reply_quote_json, created_at) VALUES (?,?,?,'user',?,'web',?,?,?,?,?)":                              true,
		"INSERT INTO runs (id, bot_id, state, agent_status, herdr_session, runtime_identity, runtime_role_policy, launch_rev, launch_model, started_at, host, host_generation) VALUES (?,?,'starting','unknown',?,?,?,?,?,?,?,?)": true,
		"INSERT INTO runs (id, bot_id, state, agent_status, workspace_id, pane_id, tab_id, adopted, agent_name, herdr_session, resume_session_id, started_at)\n         VALUES (?,?,'starting','unknown',?,?,?,1,?,?,?,?)":        true,
		"INSERT INTO turns (id, conversation_id, run_id, origin, status, delivery, client_request_id, queue_class, created_at, prompt_text, awaits_start)\n         VALUES (?,?,NULL,'web','queued','pending',?,?,?, ?,1)":        true,
		"SELECT (SELECT COUNT(*) FROM runs WHERE bot_id = ? AND id <> ?)\n              + (SELECT COUNT(*) FROM messages WHERE conversation_id = ? AND role IN ('user','assistant'))":                                             true,
		"SELECT * FROM runs WHERE bot_id = ? AND terminal_id = ? AND id <> ? AND state NOT IN ('starting','running','stopping') ORDER BY rowid DESC LIMIT 1":                                                                      true,
		"SELECT * FROM turns WHERE conversation_id=? AND client_request_id=?": true,
		"SELECT COUNT(*) FROM bots b JOIN projects p ON p.id = b.project_id\n          WHERE b.kind = 'grok' AND b.id <> ? AND p.host = ?\n            AND RTRIM(COALESCE(NULLIF(TRIM(b.cwd), ''), p.path), '/') = RTRIM(?, '/')": true,
		"SELECT COUNT(*) FROM messages WHERE conversation_id = ? AND role IN ('user','assistant')":                                                                                                                                true,
		"SELECT COUNT(*) FROM runs WHERE pane_id = ? AND id <> ? AND state IN ('starting','running','stopping')":                                                                                                                  true,
		"SELECT COUNT(*) FROM turns t JOIN messages m ON m.turn_id = t.id AND m.role = 'user' WHERE t.id = ? AND t.status = 'queued' AND m.relay_from = ? AND m.relay_unverified = 0":                                             true,
		"SELECT DISTINCT c.bot_id FROM turns t JOIN conversations c ON c.id = t.conversation_id JOIN bots b ON b.id = c.bot_id\n          WHERE t.status = 'queued' AND t.awaits_start = 1 AND b.deleted_at IS NULL\n            AND NOT EXISTS (SELECT 1 FROM runs r WHERE r.bot_id = c.bot_id AND r.state IN ('starting','running','stopping'))\n            AND {}": true,
		"SELECT EXISTS (SELECT 1 FROM turns t JOIN conversations c ON c.id=t.conversation_id\n          WHERE c.bot_id=? AND t.status='queued' AND t.awaits_start=1 AND {})":                                                                                                                                                                                           true,
		"SELECT agent_name FROM runs WHERE bot_id=? AND agent_name IS NOT NULL ORDER BY rowid DESC LIMIT 1":                                                                                                                                                                                                                                                            true,
		"SELECT b.id, b.name, p.label FROM fork_ops f JOIN bots b ON b.id=f.source_bot_id JOIN projects p ON p.id=b.project_id WHERE f.target_bot_id=? ORDER BY f.created_at DESC LIMIT 1":                                                                                                                                                                             true,
		"SELECT c.bot_id FROM turns t JOIN conversations c ON c.id = t.conversation_id WHERE t.id=?":                                                                                                                                                                                                                                                                   true,
		"SELECT content, attachments_json FROM messages WHERE turn_id=? AND role='user' ORDER BY created_at, rowid LIMIT 1":                                                                                                                                                                                                                                            true,
		"SELECT disabled FROM kind_prefs WHERE host=? AND kind=?":                                                                                                                                                                                                                                                               true,
		"SELECT id, message_id FROM context_lost_notices\n          WHERE bot_id = ? AND native_session_id = ? AND retired_at IS NULL":                                                                                                                                                                                          true,
		"SELECT native_session_id FROM runs\n          WHERE bot_id = ? AND native_session_id IS NOT NULL\n          ORDER BY (transcript_path IS NULL), started_at DESC, rowid DESC LIMIT 1":                                                                                                                                   true,
		"SELECT native_session_id, transcript_path FROM runs\n              WHERE bot_id = ? AND native_session_id IS NOT NULL ORDER BY started_at DESC, rowid DESC LIMIT 1":                                                                                                                                                    true,
		"SELECT native_session_id, transcript_path FROM runs\n          WHERE bot_id = ? AND ended_at IS NOT NULL AND native_session_id IS NOT NULL\n          ORDER BY (transcript_path IS NULL), started_at DESC, rowid DESC LIMIT 1":                                                                                         true,
		"SELECT p.host FROM bots b JOIN projects p ON p.id=b.project_id WHERE b.id=?":                                                                                                                                                                                                                                           true,
		"SELECT r.agent_name FROM bots b JOIN runs r ON r.rowid=(SELECT r2.rowid FROM runs r2 WHERE r2.bot_id=b.id AND r2.agent_name IS NOT NULL ORDER BY r2.rowid DESC LIMIT 1) WHERE b.parent_bot_id=? AND b.deleted_at IS NULL ORDER BY r.agent_name":                                                                        true,
		"SELECT session_id, source_bot_id FROM fork_ops\n          WHERE target_bot_id = ? AND state IN ('created','started') AND session_id != ''\n            AND NOT EXISTS (SELECT 1 FROM runs WHERE bot_id = ? AND native_session_id IS NOT NULL AND native_session_id != '')\n          ORDER BY created_at DESC LIMIT 1": true,
		"SELECT status, awaits_start, awaits_idle, origin, queue_class FROM turns WHERE id=?":                                                                                                                                                                                                                                   true,
		"SELECT t.id FROM turns t JOIN conversations c ON c.id = t.conversation_id\n          WHERE c.bot_id = ? AND t.status = 'queued' AND t.awaits_start = 1 ORDER BY t.created_at, t.id":                                                                                                                                    true,
		"SELECT t.id FROM turns t JOIN conversations c ON c.id = t.conversation_id\n          WHERE c.bot_id = ? AND t.status = 'queued' AND t.awaits_start = 1":                                                                                                                                                                true,
		"SELECT transcript_path FROM runs WHERE bot_id = ? AND native_session_id = ? AND transcript_path IS NOT NULL\n              ORDER BY started_at DESC, rowid DESC LIMIT 1":                                                                                                                                               true,
		"SELECT transcript_path FROM runs WHERE bot_id = ? AND native_session_id = ? AND transcript_path IS NOT NULL AND transcript_path != ''\n                  ORDER BY started_at DESC, rowid DESC LIMIT 1":                                                                                                                 true,
		"UPDATE context_lost_notices SET retired_at = ? WHERE id = ? AND retired_at IS NULL":                                                                                                                                                                                                                                    true,
		"UPDATE projects SET workspace_id = ? WHERE id = ?":                                    true,
		"UPDATE runs SET agent_name = ? WHERE id = ?":                                          true,
		"UPDATE runs SET agent_status = ? WHERE id = ? AND agent_status = 'unknown'":           true,
		"UPDATE runs SET agy_send_now = ? WHERE id = ?":                                        true,
		"UPDATE runs SET cli_version = ? WHERE id = ?":                                         true,
		"UPDATE runs SET codex_instant_interrupt = ? WHERE id = ?":                             true,
		"UPDATE runs SET daemon_url_injected=? WHERE id=?":                                     true,
		"UPDATE runs SET native_session_id = ? WHERE id = ?":                                   true,
		"UPDATE runs SET native_session_id = COALESCE(native_session_id, ?) WHERE id = ?":      true,
		"UPDATE runs SET policy_rev = ? WHERE id = ?":                                          true,
		"UPDATE runs SET resume_session_id = ? WHERE id = ?":                                   true,
		"UPDATE runs SET runtime_model = ?, runtime_effort = ?, runtime_fast = ? WHERE id = ?": true,
		"UPDATE runs SET workspace_id = ?, pane_id = ?, tab_id = ? WHERE id = ?":               true,
		"UPDATE runs SET workspace_id = ?, pane_id = ?, tab_id = ?, terminal_id = ?, native_session_id = ?, agent_name = ?,\n            adopted = 1, resume_session_id = NULL, resume_outcome = 'verified'\n          WHERE id = ? AND state = 'starting'": true,
		"UPDATE turns SET start_error=? WHERE id=? AND status='queued' AND start_error IS NOT ?": true,
		"UPDATE turns SET start_error=? WHERE id=? AND status='queued' AND start_error IS NULL":  true,
	}
	ours := map[string]bool{}
	for label, s := range goSQL {
		ours[s] = true
		if !want[s] {
			t.Errorf("%s is not in the pinned statement set:\n%s", label, s)
		}
	}
	for s := range want {
		if !ours[s] {
			t.Errorf("pinned statement has no Go SQL:\n%s", s)
		}
	}
}
