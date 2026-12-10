package stateview

import "testing"

func TestStateSQLIsRustsVerbatim(t *testing.T) {
	for name, c := range map[string][2]string{
		"live_projects": {liveProjectsSQL, "SELECT * FROM projects WHERE deleted_at IS NULL ORDER BY position, created_at"},
		"scheduled":     {scheduledBotsSQL, "SELECT DISTINCT bot_id FROM schedules WHERE deleted_at IS NULL"},
		"policy_revs":   {policyRevsSQL, "SELECT bot_id, policy_rev FROM runs WHERE state IN ('starting','running','stopping') AND policy_rev IS NOT NULL"},
		"queued_turns": {queuedTurnsSQL, "SELECT t.*, c.bot_id AS queue_bot_id FROM turns t JOIN conversations c ON c.id = t.conversation_id\n" +
			"          WHERE t.status = 'queued' ORDER BY CASE t.queue_class WHEN 'user' THEN 0 WHEN 'relay' THEN 1 ELSE 2 END, t.created_at, t.id"},
		"marks": {marksSQL, "SELECT r.bot_id, r.read_at, r.message_id, m.rowid\n" +
			"           FROM bot_reads r\n" +
			"           LEFT JOIN messages m ON m.id = r.message_id AND m.created_at = r.read_at\n" +
			"            AND m.conversation_id IN (SELECT id FROM conversations WHERE bot_id = r.bot_id)"},
		"visible_bots": {visibleBotsSQL, "WITH RECURSIVE owned(id) AS (\n" +
			"             SELECT id FROM bots WHERE id = ?\n" +
			"             UNION\n" +
			"             SELECT child.id FROM bots child JOIN owned parent ON child.parent_bot_id = parent.id\n" +
			"         )\n" +
			"         SELECT id FROM owned"},
		"unread": {unreadSQL, "SELECT c.bot_id, COUNT(DISTINCT COALESCE(m.turn_id, 'msg:' || m.id))\n" +
			"           FROM conversations c\n" +
			"           LEFT JOIN bot_reads r ON r.bot_id = c.bot_id\n" +
			"           CROSS JOIN messages m INDEXED BY messages_assistant_unread\n" +
			"           LEFT JOIN messages read_m ON read_m.id = r.message_id AND read_m.created_at = r.read_at\n" +
			"            AND read_m.conversation_id = c.id\n" +
			"          WHERE c.bot_id NOT IN (SELECT id FROM bots WHERE deleted_at IS NOT NULL) AND m.conversation_id = c.id AND m.created_at >= COALESCE(r.read_at, '') AND m.role = 'assistant'\n" +
			"            AND NOT EXISTS (SELECT 1 FROM turns kt WHERE kt.id = m.turn_id AND (kt.client_request_id LIKE 'keep-warm:%' OR kt.client_request_id LIKE 'keepalive:%'\n" +
			"                 OR ((kt.client_request_id LIKE 'child-done:%' OR kt.client_request_id LIKE 'child-blocked:%')\n" +
			"                     AND NOT EXISTS (SELECT 1 FROM messages um WHERE um.turn_id = kt.id AND um.role = 'user'\n" +
			"                                      AND um.content NOT LIKE '[daemon 自動通知，不是 bot_request]%'))))\n" +
			"            AND NOT (EXISTS (SELECT 1 FROM bots eb JOIN projects ep ON ep.id = eb.project_id WHERE eb.id = c.bot_id AND ep.mode = 'expert' AND COALESCE(eb.role, '') <> 'manager')\n" +
			"                 AND EXISTS (SELECT 1 FROM messages um WHERE um.turn_id = m.turn_id AND um.role = 'user' AND um.relay_from IS NOT NULL)\n" +
			"                 AND NOT EXISTS (SELECT 1 FROM messages um WHERE um.turn_id = m.turn_id AND um.role = 'user' AND um.relay_from IS NULL))\n" +
			"            AND (r.bot_id IS NULL OR m.created_at > r.read_at OR (m.created_at = r.read_at AND\n" +
			"                 CASE WHEN read_m.rowid IS NULL THEN m.id > r.message_id ELSE m.rowid > read_m.rowid END))\n" +
			"          GROUP BY c.bot_id"},
	} {
		if c[0] != c[1] {
			t.Errorf("%s drifted from Rust:\n%q\nwant\n%q", name, c[0], c[1])
		}
	}
}
