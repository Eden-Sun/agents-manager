package hookproc

import (
	"context"
	"database/sql"
	"strings"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/agy/statusline"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/delivertext"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/agyinsert"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/hookrecv"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/rstime"
)

func conversationID(payload any, camel, snake string) *string {
	for _, k := range []string{camel, snake} {
		if v := nonEmpty(payload, k); v != nil {
			return v
		}
	}
	return nil
}

func (p *Processor) agySubagentEvent(ctx context.Context, e *event) (bool, error) {
	k := e.kind
	about := k.Type == hookrecv.Identity || k.Type == hookrecv.TurnComplete || k.Type == hookrecv.TurnFailed ||
		k.Type == hookrecv.Ignore && k.Why == hookrecv.AgyNotIdleReason
	if !about {
		return false, nil
	}
	conv := conversationID(e.body.Payload, "conversationId", "conversation_id")
	root := conversationID(e.body.Payload, "rootConversationId", "root_conversation_id")
	if conv == nil || root == nil || *conv == *root || e.run == nil {
		return false, nil
	}
	for _, s := range []*string{e.run.NativeSessionID, e.run.ResumeSessionID} {
		if s != nil && strings.TrimSpace(*s) == *conv {
			return false, nil
		}
	}
	var copied bool
	err := p.read(func(q db.CoreConn) error {
		var err error
		copied, _, err = scalar[bool](ctx, q, "SELECT EXISTS(SELECT 1 FROM agy_conversation_copies WHERE id = ? AND bot_id = ?)", *conv, e.bot.ID)
		return err
	})
	return err == nil && !copied, err
}

func agyInput(payload any) *string {
	for _, k := range []string{"lastUserMessage", "last_user_message", "lastUserInput", "last_user_input"} {
		if v := nonEmpty(payload, k); v != nil {
			return v
		}
	}
	return nil
}

func column(ctx context.Context, q db.CoreConn, query string, args ...any) ([]string, error) {
	rows, err := q.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var s string
		if err := rows.Scan(db.StrictDests(&s)...); err != nil {
			return nil, err
		}
		out = append(out, s)
	}
	return out, rows.Err()
}

func supplements(ctx context.Context, q db.CoreConn, turn string) ([]string, error) {
	rows, err := q.QueryContext(ctx, "SELECT content, attachments_json, reply_quote_json FROM messages WHERE turn_id = ? AND role = 'user' AND sent_via = 'supplement' ORDER BY created_at, rowid", turn)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var content string
		var files, reply sql.NullString
		if err := rows.Scan(db.StrictDests(&content, &files, &reply)...); err != nil {
			return nil, err
		}
		out = append(out, delivertext.Candidates(content, nullable(files), nullable(reply))...)
	}
	return out, rows.Err()
}

func nullable(s sql.NullString) *string {
	if !s.Valid {
		return nil
	}
	return &s.String
}

func (p *Processor) sentTexts(ctx context.Context, turn db.Turn) (texts []string, err error) {
	err = p.read(func(q db.CoreConn) error {
		prompt := deref(turn.PromptText)
		if strings.TrimSpace(prompt) == "" {
			messages, err := column(ctx, q, "SELECT content FROM messages WHERE turn_id = ? AND role = 'user' ORDER BY created_at", turn.ID)
			if err != nil || len(messages) == 0 {
				return err
			}
			prompt = messages[0]
		}
		if strings.TrimSpace(prompt) == "" {
			return nil
		}
		more, err := supplements(ctx, q, turn.ID)
		texts = append([]string{prompt}, more...)
		return err
	})
	return texts, err
}

func (p *Processor) agyOlderOwner(ctx context.Context, e *event) (*db.Turn, error) {
	seen := agyInput(e.body.Payload)
	if seen == nil {
		return nil, nil
	}
	current, err := p.inFlight(ctx, e.run.ID)
	if err != nil {
		return nil, err
	}
	currentID := ""
	if current != nil {
		currentID = current.ID
		texts, err := p.sentTexts(ctx, *current)
		if err != nil {
			return nil, err
		}
		if !hookrecv.AnswersNoneOf(texts, seen) {
			sentAt := current.DeliveredAt
			if sentAt == nil {
				sentAt = &current.CreatedAt
			}
			if !firedBefore(e.body.ReceivedAt, sentAt) {
				return nil, nil
			}
		}
	}
	var older []db.Turn
	if err := p.read(func(q db.CoreConn) error {
		ids, err := column(ctx, q, "SELECT id FROM turns WHERE run_id = ? AND id <> ? AND origin <> 'external'\n"+
			"            AND (status = 'completed_fallback' OR (status = 'completed' AND ?))\n"+
			"          ORDER BY created_at DESC, rowid DESC LIMIT 5", e.run.ID, currentID, current != nil)
		if err != nil {
			return err
		}
		for _, id := range ids {
			turn, err := db.Fetch[db.Turn](ctx, q, id)
			if err != nil {
				return err
			}
			if turn != nil {
				older = append(older, *turn)
			}
		}
		return nil
	}); err != nil {
		return nil, err
	}
	for _, turn := range older {
		texts, err := p.sentTexts(ctx, turn)
		if err != nil {
			return nil, err
		}
		if texts != nil && !hookrecv.AnswersNoneOf(texts, seen) {
			return &turn, nil
		}
	}
	return nil, nil
}

func firedBefore(fired, sent *string) bool {
	if fired == nil || sent == nil {
		return false
	}
	f, ok1 := rstime.ParseRFC3339(*fired)
	s, ok2 := rstime.ParseRFC3339(*sent)
	return ok1 && ok2 && f.Add(hookrecv.ResendClockSkew).Compare(s) < 0
}

func (p *Processor) adoptStatuslineModel(ctx context.Context, run db.Run, bot db.Bot, payload any) (bool, error) {
	seen, ok := statusline.ModelSlugFromStatusline(payload)
	if !ok || bot.ManagedBy == "child" || run.RuntimeModel == nil || *run.RuntimeModel == seen {
		return false, nil
	}
	n, err := p.exec(ctx, "UPDATE runs SET runtime_model = ? WHERE id = ?", seen, run.ID)
	return n > 0, err
}

func isPreInvocation(payload any) bool {
	name, ok := str(payload, "hookEventName", "hook_event_name")
	return ok && strings.EqualFold(name, "preinvocation")
}

func (p *Processor) confirmAgyPreInvocationDelivery(ctx context.Context, e *event, local bool) error {
	if !local || e.admitted == nil || e.body.Truncated || !isPreInvocation(e.body.Payload) {
		return nil
	}
	raw, _ := str(e.body.Payload, "lastUserInput", "last_user_input")
	input := strings.TrimSpace(raw)
	fired := parseTime(e.body.ReceivedAt)
	if input == "" || fired == nil || fired.After(p.Clock.Now().Add(5*time.Second)) {
		return nil
	}
	normalize := func(s string) string { return strings.ReplaceAll(strings.TrimSpace(s), "\r\n", "\n") }
	type match struct {
		id, delivered string
		verified      int64
	}
	var matches []match
	if err := p.read(func(q db.CoreConn) error {
		rows, err := q.QueryContext(ctx, "SELECT id, prompt_text, delivered_at, delivery_verified FROM turns\n"+
			"          WHERE run_id = ? AND status = 'in_flight' AND delivery = 'ok'\n"+
			"            AND origin != 'external'", e.run.ID)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var id string
			var prompt, delivered sql.NullString
			var verified int64
			if err := rows.Scan(db.StrictDests(&id, &prompt, &delivered, &verified)...); err != nil {
				return err
			}
			at := parseTime(nullable(delivered))
			if prompt.Valid && at != nil && !at.After(*fired) && normalize(prompt.String) == normalize(input) {
				matches = append(matches, match{id, delivered.String, verified})
			}
		}
		return rows.Err()
	}); err != nil {
		return err
	}
	if len(matches) != 1 || matches[0].verified != 0 {
		return nil
	}
	n, err := p.exec(ctx, "UPDATE turns SET delivery_verified = 1\n"+
		"          WHERE id = ? AND run_id = ? AND status = 'in_flight' AND delivery = 'ok'\n"+
		"            AND delivery_verified = 0 AND delivered_at = ?", matches[0].id, e.run.ID, matches[0].delivered)
	if err == nil && n > 0 {
		p.Host.EmitTurn(ctx, ports.TurnID(matches[0].id))
	}
	return err
}

func (p *Processor) confirmAgySupplement(ctx context.Context, e *event) error {
	if e.body.Truncated || !isPreInvocation(e.body.Payload) {
		return nil
	}
	seen := agyInput(e.body.Payload)
	if seen == nil {
		return nil
	}
	note, err := agyinsert.ConfirmByInput(ctx, p.DB, ports.BotID(e.bot.ID), ports.RunID(e.run.ID), *seen)
	if err == nil && note != nil {
		p.Host.EmitMessageAdded(ctx, ports.BotID(e.bot.ID), *note)
	}
	return err
}
