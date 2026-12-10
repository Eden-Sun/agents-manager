package core

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"strings"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/api/apierr"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/api/axumjson"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/kinds"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/prompt"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	sharecore "github.com/Eden-Sun/agents-manager/godaemon/internal/share/core"
)

const (
	botKindRoleSQL   = "SELECT kind, role FROM bots WHERE id = ?"
	maxRequestIDLen  = 200
	withdrawnPrefix  = "withdrawn:"
	relayReqPrefix   = "relay-request:"
	relayResultPrefx = "relay-result:"
)

type Prompter interface {
	PromptFromAPI(ctx context.Context, bot, text, crid string, attachments []string, relay prompt.RelaySrc, sendNow bool, clearDraft *string) (ports.PromptOut, error)
	PromptFromAPIQueueIfBusy(ctx context.Context, bot, text, crid string, attachments []string, relay prompt.RelaySrc, sendNow bool, clearDraft *string) (ports.PromptOut, error)
}

type StartingPrompter interface {
	PromptStartingOrQueue(ctx context.Context, bot, text, crid string, attachments []string, relay prompt.RelaySrc, queueIfBusy bool) (ports.PromptOut, error)
}

type DraftSubmitter interface {
	SubmitComposerDraft(ctx context.Context, bot, expectDraft, crid string) (ports.PromptOut, error)
}

type promptIn struct {
	text, crid, replyTo, draftToken, track, cluster, cacheTTL, relayFrom *string
	attachments, replyQuote                                              json.RawMessage
	expectResult, ack, sendNow, startIfStopped, queueIfBusy              bool
	clearDraft, submitDraft, shareReplyVisible                           bool
}

func init() {
	deps.RouteWrite(http.MethodPost, "/api/bots/{id}/prompt", Group, deps.UserAndBot, ready(promptBot))
}

func decodePrompt(r *http.Request) (promptIn, []string, bool) {
	var b promptIn
	text := ""
	b.text = &text
	ok := axumjson.Decode(r, map[string]axumjson.Field{
		"text": {Dst: b.text}, "client_request_id": {Dst: &b.crid}, "expect_result": {Dst: &b.expectResult},
		"attachments": {Dst: &b.attachments}, "relay_from": {Dst: &b.relayFrom}, "ack": {Dst: &b.ack},
		"reply_to": {Dst: &b.replyTo}, "reply_quote": {Dst: &b.replyQuote}, "send_now": {Dst: &b.sendNow},
		"start_if_stopped": {Dst: &b.startIfStopped}, "queue_if_busy": {Dst: &b.queueIfBusy},
		"clear_draft": {Dst: &b.clearDraft}, "submit_draft": {Dst: &b.submitDraft},
		"expect_draft_token": {Dst: &b.draftToken}, "share_reply_visible": {Dst: &b.shareReplyVisible},
		"track": {Dst: &b.track}, "cluster": {Dst: &b.cluster}, "cache_ttl": {Dst: &b.cacheTTL},
	})
	if !ok {
		return b, nil, false
	}
	attachments, ok := stringList(b.attachments)
	return b, attachments, ok
}

func stringList(raw json.RawMessage) ([]string, bool) {
	out := []string{}
	if raw == nil {
		return out, true
	}
	var items []json.RawMessage
	if len(raw) == 0 || raw[0] != '[' || json.Unmarshal(raw, &items) != nil {
		return nil, false
	}
	for _, item := range items {
		var s string
		if !axumjson.DecodeObject([]byte(`{"v":`+string(item)+`}`), map[string]axumjson.Field{"v": {Dst: &s, Required: true}}) {
			return nil, false
		}
		out = append(out, s)
	}
	return out, true
}

func trimmed(s *string) string {
	if s == nil {
		return ""
	}
	return strings.TrimSpace(*s)
}

func validateRequestID(label, s string) (string, error) {
	t := strings.TrimSpace(s)
	ok := t != "" && len(t) <= maxRequestIDLen
	for i := 0; ok && i < len(t); i++ {
		c := t[i]
		ok = (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '.' || c == '_' || c == ':' || c == '-'
	}
	if !ok {
		return "", bad(fmt.Sprintf("%s must be 1..=%d chars of [A-Za-z0-9._:-]", label, maxRequestIDLen))
	}
	return t, nil
}

func badValue(body map[string]any) *ports.LcError {
	return &ports.LcError{Kind: ports.LcBadValue, Body: body}
}

func botKindRole(ctx context.Context, s *db.CoreStore, id string) (kind, role *string, err error) {
	err = s.Read(func(q db.CoreConn) error {
		rows, err := q.QueryContext(ctx, botKindRoleSQL, id)
		if err != nil {
			return err
		}
		defer rows.Close()
		if !rows.Next() {
			return rows.Err()
		}
		var k string
		var r sql.NullString
		if err := rows.Scan(&k, &r); err != nil {
			return err
		}
		kind = &k
		if r.Valid {
			role = &r.String
		}
		return rows.Err()
	})
	return kind, role, err
}

func parseCacheTTL(kind *string, raw *string) (*int64, error) {
	if raw == nil {
		return nil, nil
	}
	var secs int64
	switch *raw {
	case "5m":
		secs = 300
	case "1h":
		secs = 3600
	default:
		return nil, badValue(map[string]any{"error": "bad_request", "reason": "cache_ttl_invalid", "allowed": []string{"5m", "1h"}})
	}
	switch {
	case kind != nil && *kind == kinds.ClaudeAPI:
		return &secs, nil
	case kind != nil && *kind == kinds.OpenAIAPI:
		return nil, badValue(map[string]any{"error": "bad_request", "reason": "cache_ttl_unsupported_for_kind"})
	}
	return nil, badValue(map[string]any{"error": "bad_request", "reason": "cache_ttl_api_bot_only"})
}

func promptBot(w http.ResponseWriter, r *http.Request, rt *Runtime) {
	b, attachments, ok := decodePrompt(r)
	if !ok {
		deps.Proxy(w, r)
		return
	}
	quote, ok := decodeReplyQuote(b.replyQuote)
	if !ok {
		deps.Proxy(w, r)
		return
	}
	out, err := runPrompt(r.Context(), rt, r.Header, principal(r), r.PathValue("id"), b, attachments, quote)
	if err != nil {
		writeErr(w, err)
		return
	}
	apierr.JSON(w, out.status, out.body)
}

func markShareReply(ctx context.Context, s *db.CoreStore, bot, message string) {
	var share bool
	err := s.Read(func(q db.CoreConn) error {
		var err error
		share, err = db.IsShareBot(ctx, q, bot)
		return err
	})
	if err != nil || !share {
		return
	}
	if err := sharecore.MarkReplyVisible(ctx, s, message); err != nil {
		slog.Warn("could not mark the share reply as visible", "bot", bot, "error", err)
	}
}
