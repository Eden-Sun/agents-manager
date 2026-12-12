package core

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"
	_ "time/tzdata"
	"unicode"
	"unicode/utf8"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/api/axumjson"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/messages"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/rstime"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/serdejson"
)

const (
	maxQuoteChars  = 1000
	replyTargetSQL = `SELECT m.role, m.content, m.created_at FROM messages m JOIN conversations c ON c.id = m.conversation_id
          WHERE m.id = ? AND c.bot_id = ? AND m.rewound_at IS NULL AND m.incomplete = 0`
)

type AgentsReader interface {
	AgentsFresh(ctx context.Context) (ports.AgentsConfig, error)
}

func refuseReply(reason string) *ports.LcError {
	return badValue(map[string]any{"error": "bad_request", "reason": reason, "sent": false})
}

func cleanQuote(raw string) (string, string) {
	var b strings.Builder
	for _, c := range raw {
		switch {
		case c == '\t':
			b.WriteRune(' ')
		case c == '\n':
			b.WriteRune('\n')
		case unicode.IsControl(c):
		default:
			b.WriteRune(c)
		}
	}
	cleaned := strings.TrimFunc(b.String(), unicode.IsSpace)
	if cleaned == "" {
		return "", "reply_quote_empty"
	}
	if utf8.RuneCountInString(cleaned) > maxQuoteChars {
		return "", "reply_quote_too_long"
	}
	return cleaned, ""
}

func whoForRole(role string) (string, bool) {
	switch role {
	case "user", "assistant":
		return role, true
	}
	return "", false
}

func whenLabel(at, now time.Time, loc *time.Location) string {
	local := rstime.InChronoTz(at, loc)
	ly, lm, ld := local.Date()
	ny, nm, nd := rstime.InChronoTz(now, loc).Date()
	if ly == ny && lm == nm && ld == nd {
		return local.Format("15:04")
	}
	year := fmt.Sprintf("%04d", ly)
	if ly < 0 || ly > 9999 {
		year = fmt.Sprintf("%+05d", ly)
	}
	return year + local.Format("-01-02 15:04")
}

func decodeReplyQuote(raw json.RawMessage) (*[2]string, bool) {
	if len(raw) == 0 || string(raw) == "null" {
		return nil, true
	}
	var id, quote string
	if !axumjson.DecodeObject(raw, map[string]axumjson.Field{"message_id": {Dst: &id, Required: true}, "quote": {Dst: &quote, Required: true}}) {
		return nil, false
	}
	return &[2]string{id, quote}, true
}

func (rt *Runtime) location(ctx context.Context) (*time.Location, error) {
	cfg, err := rt.Agents.AgentsFresh(ctx)
	if err != nil {
		return nil, err
	}
	if loc, err := time.LoadLocation(cfg.TimeZone()); err == nil {
		return loc, nil
	}
	loc, _ := time.LoadLocation(ports.DefaultUserTimeZone)
	return loc, nil
}

func resolveReply(ctx context.Context, rt *Runtime, bot string, in *[2]string, text string, submitDraft bool, now time.Time) (*string, error) {
	if in == nil {
		return nil, nil
	}
	if submitDraft {
		return nil, refuseReply("reply_quote_with_submit_draft")
	}
	if strings.HasPrefix(strings.TrimLeftFunc(text, unicode.IsSpace), "/") {
		return nil, refuseReply("reply_quote_with_command")
	}
	quote, why := cleanQuote(in[1])
	if why != "" {
		return nil, refuseReply(why)
	}
	var role, content, created string
	found := false
	err := rt.Store.Read(func(q db.CoreConn) error {
		rows, err := q.QueryContext(ctx, replyTargetSQL, in[0], bot)
		if err != nil {
			return err
		}
		defer rows.Close()
		if rows.Next() {
			found = true
			if err := rows.Scan(&role, &content, &created); err != nil {
				return err
			}
		}
		return rows.Err()
	})
	if err != nil {
		return nil, &ports.LcError{Kind: ports.LcUpstream, Message: err.Error()}
	}
	if !found {
		return nil, refuseReply("reply_target_not_found")
	}
	who, ok := whoForRole(role)
	if !ok || strings.TrimFunc(content, unicode.IsSpace) == "" {
		return nil, refuseReply("reply_target_not_quotable")
	}
	parsed, ok := rstime.ParseRelaxed(created)
	if !ok {
		return nil, refuseReply("reply_target_not_quotable")
	}
	at := parsed.Instant
	if parsed.Leap {
		at = at.Add(-time.Second)
	}
	loc, err := rt.location(ctx)
	if err != nil {
		return nil, err
	}
	out, err := serdejson.MarshalString(messages.ReplyQuote{MessageID: in[0], Who: who, When: whenLabel(at, now, loc), Quote: quote})
	if err != nil {
		return nil, &ports.LcError{Kind: ports.LcUpstream, Message: err.Error()}
	}
	return &out, nil
}
