package hookinbox

import (
	"context"
	"crypto/sha256"
	"fmt"
	"maps"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/hookrecv"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/muse"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/rstime"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/serdejson"
)

type Source string

const (
	SourceHTTP   Source = "http"
	SourceSpool  Source = "spool"
	SourceRemote Source = "remote"
)

const (
	UnparseableBodyReason = "unparseable hook body"
	keepProcessed         = 24 * time.Hour
	maxErrorBytes         = 500
)

type Accepted int

const (
	Stored Accepted = iota
	Duplicate
)

type Pending struct {
	ID       string
	BotID    ports.BotID
	BodyJSON string
	Attempts int64
}

type Inbox struct {
	DB    *db.CoreStore
	Clock ports.Clock
}

func object(v any) map[string]any {
	m, _ := v.(map[string]any)
	return m
}

func stringField(payload any, keys ...string) string {
	for _, k := range keys {
		if v, ok := object(payload)[k].(string); ok && v != "" {
			return v
		}
	}
	return ""
}

func legacyKey(body hookrecv.HookBody) (string, bool) {
	if body.ReceivedAt == nil || *body.ReceivedAt == "" {
		return "", false
	}
	p := body.Payload
	return strings.Join([]string{
		body.Provider,
		*body.ReceivedAt,
		stringField(p, "hook_event_name", "hookEventName", "type"),
		stringField(p, "session_id", "sessionId", "thread-id"),
		stringField(p, "prompt_id", "promptId", "turn-id", "turnId", "turn_id"),
	}, "|"), true
}

func present(m map[string]any, first, second string) any {
	if v, ok := m[first]; ok {
		return v
	}
	return m[second]
}

func codexCompletion(body hookrecv.HookBody) (session, turn string, ok bool) {
	if body.Provider != "codex" {
		return "", "", false
	}
	p := object(body.Payload)
	if active, _ := present(p, "stop_hook_active", "stopHookActive").(bool); active {
		return "", "", false
	}
	kind, _ := p["type"].(string)
	event, _ := present(p, "hook_event_name", "hookEventName").(string)
	if kind != "agent-turn-complete" && !(len(event) == 4 && strings.EqualFold(event, "stop")) {
		return "", "", false
	}
	session = stringField(body.Payload, "session_id", "sessionId", "thread-id")
	turn = stringField(body.Payload, "turn_id", "turnId", "turn-id", "prompt_id", "promptId")
	return session, turn, session != "" && turn != ""
}

func discriminator(body hookrecv.HookBody) (string, bool) {
	var label string
	var keys []string
	event := stringField(body.Payload, "hook_event_name", "hookEventName", "type")
	if body.Provider == "muse" {
		var field string
		active, _ := object(body.Payload)["stop_hook_active"].(bool)
		switch {
		case event == "Stop" && !active:
			field = "last_assistant_message"
		case event == "UserPromptSubmit":
			field = "prompt"
		}
		if field != "" {
			return fmt.Sprintf("%s-sha256:%x", field, sha256.Sum256([]byte(stringField(body.Payload, field)))), true
		}
	}
	switch event {
	case "PostToolUse":
		label, keys = "tool_use_id", []string{"tool_use_id", "toolUseId"}
	case "SubagentStart", "SubagentStop":
		label, keys = "agent_id", []string{"agent_id", "agentId"}
	default:
		return "", false
	}
	if id := stringField(body.Payload, keys...); id != "" {
		return label + ":" + id, true
	}
	raw, err := serdejson.Marshal(body.Payload)
	if err != nil {
		return "", false
	}
	return fmt.Sprintf("payload-sha256:%x", sha256.Sum256(raw)), true
}

func DedupeKey(body hookrecv.HookBody) (string, bool) {
	if session, turn, ok := codexCompletion(body); ok {
		return fmt.Sprintf("codex|completed|%d:%s:%d:%s", len(session), session, len(turn), turn), true
	}
	if body.Provider == "muse" && stringField(body.Payload, "hook_event_name") == "Stop" {
		session := stringField(body.Payload, "session_id")
		turn := stringField(body.Payload, "prompt_id", "turn_id")
		if d, ok := discriminator(body); ok && session != "" && turn != "" {
			return fmt.Sprintf("muse|stop|%d:%s|%d:%s|%s", len(session), session, len(turn), turn, d), true
		}
	}
	base, ok := legacyKey(body)
	if !ok {
		return "", false
	}
	if d, ok := discriminator(body); ok {
		return base + "|" + d, true
	}
	return base, true
}

func (in Inbox) iso(offset time.Duration) string {
	return rstime.Time{Instant: in.Clock.Now().Add(offset)}.ISOMillis()
}

func alreadyUnderLegacyKey(ctx context.Context, q db.CoreConn, body hookrecv.HookBody) (bool, error) {
	key, hasKey := legacyKey(body)
	want, hasDiscriminator := discriminator(body)
	if !hasKey || !hasDiscriminator {
		return false, nil
	}
	rows, err := q.QueryContext(ctx, "SELECT body_json FROM hook_events WHERE bot_id = ? AND dedupe_key = ?", body.BotID, key)
	if err != nil {
		return false, err
	}
	defer rows.Close()
	if !rows.Next() {
		return false, rows.Err()
	}
	var raw string
	if err := rows.Scan(db.StrictDests(&raw)...); err != nil {
		return false, err
	}
	old, err := hookrecv.DecodeHookBody(raw)
	if err != nil {
		return false, nil
	}
	got, ok := discriminator(old)
	return ok && got == want, nil
}

func (in Inbox) Accept(ctx context.Context, body hookrecv.HookBody, source Source) (Accepted, error) {
	if payload := object(body.Payload); body.Provider == "muse" && payload != nil {
		payload = maps.Clone(payload)
		muse.Normalize(payload)
		body.Payload = payload
	}
	var key *string
	if k, ok := DedupeKey(body); ok {
		key = &k
	}
	raw, err := serdejson.MarshalString(body)
	if err != nil {
		return Duplicate, err
	}
	received := in.iso(0)
	if body.ReceivedAt != nil {
		received = *body.ReceivedAt
	}
	result := Duplicate
	err = in.DB.Write(ctx, func(q db.CoreConn) error {
		old, err := alreadyUnderLegacyKey(ctx, q, body)
		if err != nil || old {
			return err
		}
		res, err := q.ExecContext(ctx, "INSERT OR IGNORE INTO hook_events\n"+
			"           (id, bot_id, provider, source, dedupe_key, body_json, received_at, attempts)\n"+
			"         VALUES (?,?,?,?,?,?,?,0)",
			db.NewULID(), body.BotID, body.Provider, string(source), key, raw, received)
		if err != nil {
			return err
		}
		n, err := res.RowsAffected()
		if n > 0 {
			result = Stored
		}
		return err
	})
	return result, err
}

func (in Inbox) Pending(ctx context.Context, now string, limit int64) ([]Pending, error) {
	return in.PendingExcluding(ctx, now, limit, nil, nil)
}

func jsonList(items []string) (string, error) {
	if items == nil {
		items = []string{}
	}
	return serdejson.MarshalString(items)
}

func (in Inbox) PendingExcluding(ctx context.Context, now string, limit int64, excludeBots []ports.BotID, excludeEvents []string) ([]Pending, error) {
	bots, err := jsonList(excludeBots)
	if err != nil {
		return nil, err
	}
	events, err := jsonList(excludeEvents)
	if err != nil {
		return nil, err
	}
	var out []Pending
	err = in.DB.Read(func(q db.CoreConn) error {
		rows, err := q.QueryContext(ctx, "SELECT e.id, e.bot_id, e.body_json, e.attempts FROM hook_events e\n"+
			"         WHERE e.processed_at IS NULL AND (e.next_attempt_at IS NULL OR e.next_attempt_at <= ?)\n"+
			"           AND e.bot_id NOT IN (SELECT value FROM json_each(?))\n"+
			"           AND e.id NOT IN (SELECT value FROM json_each(?))\n"+
			"           AND NOT EXISTS (\n"+
			"             SELECT 1 FROM hook_events o\n"+
			"              WHERE o.bot_id = e.bot_id AND o.processed_at IS NULL AND o.rowid < e.rowid AND o.next_attempt_at > ?)\n"+
			"         ORDER BY e.rowid LIMIT ?", now, bots, events, now, limit)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var p Pending
			if err := rows.Scan(db.StrictDests(&p.ID, &p.BotID, &p.BodyJSON, &p.Attempts)...); err != nil {
				return err
			}
			out = append(out, p)
		}
		return rows.Err()
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

func (in Inbox) exec(ctx context.Context, query string, args ...any) error {
	return in.DB.Write(ctx, func(q db.CoreConn) error {
		_, err := q.ExecContext(ctx, query, args...)
		return err
	})
}

func (in Inbox) MarkDone(ctx context.Context, id string) error {
	return in.exec(ctx, "UPDATE hook_events SET processed_at = ?, last_error = NULL WHERE id = ?", in.iso(0), id)
}

func (in Inbox) MarkFailed(ctx context.Context, id string, attempts int64, reason string) error {
	return in.exec(ctx, "UPDATE hook_events SET attempts = ?, last_error = ?, next_attempt_at = ? WHERE id = ?",
		attempts, clip(reason), in.iso(backoff(attempts)), id)
}

func (in Inbox) MarkDead(ctx context.Context, id, reason string) error {
	return in.exec(ctx, "UPDATE hook_events SET processed_at = ?, last_error = ? WHERE id = ?", in.iso(0), clip(reason), id)
}

func clip(s string) string {
	if len(s) <= maxErrorBytes {
		return s
	}
	end := maxErrorBytes
	for end > 0 && !utf8.RuneStart(s[end]) {
		end--
	}
	return s[:end]
}

func backoff(attempts int64) time.Duration {
	exponent := min(max(attempts, 1)-1, 8)
	return time.Duration(1<<exponent) * time.Second
}

func (in Inbox) Prune(ctx context.Context) error {
	return in.exec(ctx, "DELETE FROM hook_events WHERE processed_at IS NOT NULL AND processed_at < ?", in.iso(-keepProcessed))
}
