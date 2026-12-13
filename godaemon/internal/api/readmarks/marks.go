package readmarks

import (
	"context"
	"database/sql"
	"errors"
	"strings"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/rstime"
)

func normalizeAt(at, now string) (string, bool) {
	t, ok := rstime.ParseRFC3339(strings.TrimSpace(at))
	if !ok {
		return "", false
	}
	if out := t.ISOMillis(); out <= now {
		return out, true
	}
	return now, true
}

type Mark struct {
	At  string `json:"at"`
	ID  string `json:"id"`
	Seq *int64 `json:"seq,omitempty"`
}

const upsertSQL = `INSERT INTO bot_reads (bot_id, read_at, message_id) VALUES (?, ?, ?)
 ON CONFLICT(bot_id) DO UPDATE SET read_at = excluded.read_at, message_id = excluded.message_id
  WHERE excluded.read_at > bot_reads.read_at
     OR (excluded.read_at = bot_reads.read_at AND CASE
          WHEN (SELECT m.rowid FROM messages m JOIN conversations c ON c.id = m.conversation_id
                 WHERE m.id = excluded.message_id AND m.created_at = excluded.read_at AND c.bot_id = excluded.bot_id) IS NOT NULL
           AND (SELECT m.rowid FROM messages m JOIN conversations c ON c.id = m.conversation_id
                 WHERE m.id = bot_reads.message_id AND m.created_at = bot_reads.read_at AND c.bot_id = bot_reads.bot_id) IS NOT NULL
          THEN (SELECT m.rowid FROM messages m JOIN conversations c ON c.id = m.conversation_id
                 WHERE m.id = excluded.message_id AND m.created_at = excluded.read_at AND c.bot_id = excluded.bot_id)
             > (SELECT m.rowid FROM messages m JOIN conversations c ON c.id = m.conversation_id
                 WHERE m.id = bot_reads.message_id AND m.created_at = bot_reads.read_at AND c.bot_id = bot_reads.bot_id)
          ELSE excluded.message_id > bot_reads.message_id END)`

const markSQL = `SELECT r.read_at, r.message_id, m.rowid FROM bot_reads r
  LEFT JOIN messages m ON m.id = r.message_id AND m.created_at = r.read_at
   AND m.conversation_id IN (SELECT id FROM conversations WHERE bot_id = r.bot_id)
 WHERE r.bot_id = ?`

const unreadOneSQL = `SELECT c.bot_id, COUNT(DISTINCT COALESCE(m.turn_id, 'msg:' || m.id))
   FROM conversations c
   LEFT JOIN bot_reads r ON r.bot_id = c.bot_id
   CROSS JOIN messages m INDEXED BY messages_assistant_unread
   LEFT JOIN messages read_m ON read_m.id = r.message_id AND read_m.created_at = r.read_at
    AND read_m.conversation_id = c.id
  WHERE c.bot_id = ? AND m.conversation_id = c.id AND m.created_at >= COALESCE(r.read_at, '') AND m.role = 'assistant'
    AND NOT EXISTS (SELECT 1 FROM turns kt WHERE kt.id = m.turn_id AND (kt.client_request_id LIKE 'keep-warm:%' OR kt.client_request_id LIKE 'keepalive:%'
         OR ((kt.client_request_id LIKE 'child-done:%' OR kt.client_request_id LIKE 'child-blocked:%')
             AND NOT EXISTS (SELECT 1 FROM messages um WHERE um.turn_id = kt.id AND um.role = 'user'
                              AND um.content NOT LIKE '[daemon 自動通知，不是 bot_request]%'))))
    AND NOT (EXISTS (SELECT 1 FROM bots eb JOIN projects ep ON ep.id = eb.project_id WHERE eb.id = c.bot_id AND ep.mode = 'expert' AND COALESCE(eb.role, '') <> 'manager')
         AND EXISTS (SELECT 1 FROM messages um WHERE um.turn_id = m.turn_id AND um.role = 'user' AND um.relay_from IS NOT NULL)
         AND NOT EXISTS (SELECT 1 FROM messages um WHERE um.turn_id = m.turn_id AND um.role = 'user' AND um.relay_from IS NULL))
    AND (r.bot_id IS NULL OR m.created_at > r.read_at OR (m.created_at = r.read_at AND
         CASE WHEN read_m.rowid IS NULL THEN m.id > r.message_id ELSE m.rowid > read_m.rowid END))
  GROUP BY c.bot_id`

func markInTx(ctx context.Context, tx *sql.Tx, botID, at, messageID string) (Mark, bool, error) {
	res, err := tx.ExecContext(ctx, upsertSQL, botID, at, messageID)
	if err != nil {
		return Mark{}, false, err
	}
	changed, err := res.RowsAffected()
	if err != nil {
		return Mark{}, false, err
	}
	var m Mark
	err = tx.QueryRowContext(ctx, markSQL, botID).Scan(db.StrictDests(&m.At, &m.ID, &m.Seq)...)
	return m, changed > 0, err
}

func unreadFor(ctx context.Context, q *sql.DB, botID string) (int64, error) {
	var bot string
	var n int64
	err := q.QueryRowContext(ctx, unreadOneSQL, botID).Scan(db.StrictDests(&bot, &n)...)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, nil
	}
	return n, err
}
