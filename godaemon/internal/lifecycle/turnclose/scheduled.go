package turnclose

import (
	"context"
	"database/sql"
	"encoding/json"
	"maps"
	"slices"
	"strings"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/transcriptread"
)

const scheduledNoteSQL = `role = 'system' AND content LIKE '{"type":"scheduled"%'`

func HasScheduledNote(ctx context.Context, q db.CoreConn, turnID string) (bool, error) {
	rows, err := q.QueryContext(ctx, "SELECT 1 FROM messages WHERE turn_id = ? AND "+scheduledNoteSQL+" LIMIT 1", turnID)
	if err != nil {
		return false, err
	}
	defer rows.Close()
	return rows.Next(), rows.Err()
}

type scheduledEcho struct {
	messageID string
	row       transcriptread.ScheduledRow
}

const scheduledEchoSQL = `SELECT m.id, m.content, json_extract(h.body_json, '$.payload.prompt'), json_extract(h.body_json, '$.payload.prompt_id')
	FROM turns t JOIN hook_events h ON h.id = t.claude_submit_event_id
	JOIN messages m ON m.turn_id = t.id AND m.conversation_id = t.conversation_id
	WHERE t.conversation_id = ? AND t.origin = 'external'
	AND m.role = 'user' AND m.source = 'hook' AND m.sent_via IS NULL AND m.relay_from IS NULL
	AND json_extract(h.body_json, '$.payload.prompt_id') IN (SELECT value FROM json_each(?))`

func scheduledEchoes(ctx context.Context, q db.CoreConn, conversationID string, scheduled []transcriptread.ScheduledRow) ([]scheduledEcho, error) {
	byPrompt := map[string]transcriptread.ScheduledRow{}
	for _, r := range scheduled {
		if r.PromptID != "" {
			byPrompt[r.PromptID] = r
		}
	}
	if len(byPrompt) == 0 {
		return nil, nil
	}
	ids, err := json.Marshal(slices.Collect(maps.Keys(byPrompt)))
	if err != nil {
		return nil, err
	}
	rows, err := q.QueryContext(ctx, scheduledEchoSQL, conversationID, string(ids))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []scheduledEcho
	for rows.Next() {
		var id, content, promptID string
		var submitted sql.NullString
		if err := rows.Scan(db.StrictDests(&id, &content, &submitted, &promptID)...); err != nil {
			return nil, err
		}
		if content == strings.TrimSpace(submitted.String) {
			out = append(out, scheduledEcho{id, byPrompt[promptID]})
		}
	}
	return out, rows.Err()
}

func MarkScheduled(ctx context.Context, q db.CoreConn, conversationID string, scheduled []transcriptread.ScheduledRow) ([]db.Message, error) {
	echoes, err := scheduledEchoes(ctx, q, conversationID, scheduled)
	if err != nil {
		return nil, err
	}
	var out []db.Message
	for _, e := range echoes {
		note := transcriptread.ScheduledContent(strings.TrimSpace(e.row.Text), e.row.TaskID, e.row.At)
		if _, err := q.ExecContext(ctx, "UPDATE messages SET role = 'system', content = ?, updated_at = ? WHERE id = ?", note, db.Now(), e.messageID); err != nil {
			return nil, err
		}
		m, err := db.Fetch[db.Message](ctx, q, e.messageID)
		if err != nil {
			return nil, err
		}
		if m != nil {
			out = append(out, *m)
		}
	}
	return out, nil
}
