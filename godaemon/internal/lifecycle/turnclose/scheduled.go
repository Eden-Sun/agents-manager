package turnclose

import (
	"context"
	"strings"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/transcriptread"
)

const (
	scheduledNoteSQL = `role = 'system' AND content LIKE '{"type":"scheduled"%'`
	storedAtLayout   = "2006-01-02T15:04:05.000Z"
)

func HasScheduledNote(ctx context.Context, q db.CoreConn, turnID string) (bool, error) {
	rows, err := q.QueryContext(ctx, "SELECT 1 FROM messages WHERE turn_id = ? AND "+scheduledNoteSQL+" LIMIT 1", turnID)
	if err != nil {
		return false, err
	}
	defer rows.Close()
	return rows.Next(), rows.Err()
}

func MarkScheduled(ctx context.Context, q db.CoreConn, conversationID string, row transcriptread.ScheduledRow) ([]db.Message, error) {
	at, err := time.Parse(time.RFC3339Nano, row.At)
	if err != nil {
		return nil, nil
	}
	text := strings.Join(strings.Fields(row.Text), " ")
	rows, err := q.QueryContext(ctx, `SELECT m.id, m.content FROM messages m JOIN turns t ON t.id = m.turn_id
		WHERE m.conversation_id = ? AND m.role = 'user' AND m.sent_via IS NULL AND m.relay_from IS NULL AND t.origin = 'external'
		AND m.created_at >= ? AND m.created_at <= ?`,
		conversationID, at.Add(-5*time.Second).UTC().Format(storedAtLayout), at.Add(time.Minute).UTC().Format(storedAtLayout))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var ids []string
	for rows.Next() {
		var id, content string
		if err := rows.Scan(db.StrictDests(&id, &content)...); err != nil {
			return nil, err
		}
		if have := strings.Join(strings.Fields(content), " "); have != "" && strings.HasPrefix(text, have) {
			ids = append(ids, id)
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	rows.Close()
	note := transcriptread.ScheduledContent(strings.TrimSpace(row.Text), row.TaskID, row.At)
	var out []db.Message
	for _, id := range ids {
		if _, err := q.ExecContext(ctx, "UPDATE messages SET role = 'system', content = ?, updated_at = ? WHERE id = ?", note, db.Now(), id); err != nil {
			return nil, err
		}
		m, err := db.Fetch[db.Message](ctx, q, id)
		if err != nil {
			return nil, err
		}
		if m != nil {
			out = append(out, *m)
		}
	}
	return out, nil
}
