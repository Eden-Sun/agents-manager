package portal

const (
	VisibleSQL = `m.rewound_at IS NULL AND (
       (m.role = 'user' AND m.relay_from = 'share')
       OR (m.role = 'assistant' AND COALESCE((
             SELECT IFNULL(t.relay_from, '') = 'share' OR EXISTS (SELECT 1 FROM share_reply_visible v WHERE v.message_id = t.id)
               FROM messages t
              WHERE t.id = COALESCE(
                      (SELECT u.id FROM messages u WHERE m.turn_id IS NOT NULL AND u.turn_id = m.turn_id AND u.role = 'user' ORDER BY u.rowid LIMIT 1),
                      (SELECT p.id FROM messages p WHERE p.conversation_id = m.conversation_id AND p.role = 'user' AND p.rowid < m.rowid
                        ORDER BY p.rowid DESC LIMIT 1))
           ), 1))
     )`
	sqlListTpl = `SELECT m.id, m.role, m.content, m.attachments_json, m.relay_from, m.created_at FROM messages m
              WHERE m.conversation_id = ? AND m.rowid < ? AND {VISIBLE_SQL}
              ORDER BY m.rowid DESC LIMIT ?`
	sqlCursor     = `SELECT rowid FROM messages WHERE id = ? AND conversation_id = ? AND role IN ('user','assistant')`
	sqlFreshTouch = `SELECT EXISTS(SELECT 1 FROM bot_shares WHERE bot_id = ? AND last_used_at >= ?)`
	sqlVisibleTpl = `SELECT EXISTS(SELECT 1 FROM messages m WHERE m.id = ? AND {VISIBLE_SQL})`
)
