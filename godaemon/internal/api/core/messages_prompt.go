package core

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/api/axumjson"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/auth"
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
	deps.RouteWrite(http.MethodPost, "/api/bots/{id}/prompt", Group, deps.UserAndProxiedBot, ready(promptBot))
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

func apiKindRefusal(kind, role *string, name string, b promptIn, attachments []string) error {
	if kind == nil {
		return nil
	}
	if *kind == kinds.OpenAIAPI {
		if len(attachments) > 0 {
			return badValue(map[string]any{"error": "bad_request", "reason": "attachments_unsupported_for_kind", "kind": kinds.OpenAIAPI, "message": "openai-api 不支援附件", "sent": false})
		}
		text := strings.TrimSpace(*b.text)
		if text == "/compact" || strings.HasPrefix(text, "/compact ") {
			return badValue(map[string]any{"error": "compact_unsupported", "kind": kinds.OpenAIAPI, "message": "openai-api has no /compact command", "sent": false})
		}
	}
	if !kinds.IsAPI(*kind) {
		return nil
	}
	advisor := role != nil && *role == "advisor"
	if b.relayFrom != nil {
		if !advisor {
			return forbiddenBody(map[string]any{
				"error":   "member_not_dispatchable",
				"message": name + " 是 " + *kind + "（純 API 模型），只接受顧問請教，或母子模式下同專案頂層 bot 的請教（--expect-result）",
				"sent":    false,
			})
		}
		if !b.expectResult {
			return bad("api_native_prompt_unsupported: advisor requires expect_result")
		}
		if len(attachments) > 0 {
			return bad("api_native_prompt_unsupported")
		}
	}
	if b.sendNow || b.clearDraft || b.submitDraft || b.shareReplyVisible || b.ack || b.replyTo != nil {
		return bad("api_native_prompt_unsupported")
	}
	if !advisor && (b.startIfStopped || b.queueIfBusy) {
		return bad("api_native_prompt_unsupported")
	}
	return nil
}

func promptBot(w http.ResponseWriter, r *http.Request, rt *Runtime) {
	if principal(r).Kind != auth.User || r.Header.Get("X-AM-Bot-Id") != "" {
		deps.Proxy(w, r)
		return
	}
	b, attachments, ok := decodePrompt(r)
	if !ok {
		rejectJSON(w, r)
		return
	}
	quote, ok := decodeReplyQuote(b.replyQuote)
	if !ok {
		deps.Proxy(w, r)
		return
	}
	out, err := promptAsUser(r.Context(), rt, r.PathValue("id"), b, attachments, quote)
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

func promptAsUser(ctx context.Context, rt *Runtime, id string, b promptIn, attachments []string, quote *[2]string) (ports.PromptOut, error) {
	var none ports.PromptOut
	kind, role, err := botKindRole(ctx, rt.Store, id)
	if err != nil {
		return none, &ports.LcError{Kind: ports.LcUpstream, Message: "bot_kind_unconfirmed"}
	}
	var name string
	if b.relayFrom != nil && kind != nil && kinds.IsAPI(*kind) {
		if name, err = botName(ctx, rt.Store, id); err != nil {
			return none, up(err)
		}
	}
	if err := apiKindRefusal(kind, role, name, b, attachments); err != nil {
		return none, err
	}
	crid := db.NewULID()
	if given := trimmed(b.crid); given != "" {
		if crid, err = validateRequestID("client_request_id", given); err != nil {
			return none, err
		}
	}
	reply, err := resolveReply(ctx, rt, id, quote, *b.text, b.submitDraft, time.Now())
	if err != nil {
		return none, err
	}
	if strings.HasPrefix(crid, relayReqPrefix) || strings.HasPrefix(crid, relayResultPrefx) || strings.HasPrefix(crid, withdrawnPrefix) {
		return none, bad("client_request_id uses a reserved daemon prefix")
	}
	if err := refuseUserRelay(ctx, rt.Store, id, b.relayFrom); err != nil {
		return none, err
	}
	if b.expectResult {
		return none, bad("expect_result requires a bot principal")
	}
	ttl, err := parseCacheTTL(kind, b.cacheTTL)
	if err != nil {
		return none, err
	}
	src := prompt.TrustedRelay(nil)
	src.CacheTTL = ttl
	src.ReplyJSON = reply
	var expect *string
	if b.clearDraft || b.submitDraft {
		if trimmed(b.draftToken) == "" {
			return none, bad("clear_draft / submit_draft need expect_draft_token (the token the 409 showed)")
		}
		expect = b.draftToken
	}
	var out ports.PromptOut
	switch {
	case b.submitDraft:
		if b.clearDraft || b.sendNow || b.startIfStopped || b.queueIfBusy || len(attachments) > 0 {
			return none, bad("submit_draft sends the composer's draft as it is; it takes no other options")
		}
		out, err = rt.Drafts.SubmitComposerDraft(ctx, id, *expect, crid)
	case b.startIfStopped && !b.sendNow && !b.clearDraft:
		out, err = rt.Starting.PromptStartingOrQueue(ctx, id, *b.text, crid, attachments, src, b.queueIfBusy)
	case b.queueIfBusy && !b.clearDraft:
		out, err = rt.Prompt.PromptFromAPIQueueIfBusy(ctx, id, *b.text, crid, attachments, src, b.sendNow, expect)
	default:
		out, err = rt.Prompt.PromptFromAPI(ctx, id, *b.text, crid, attachments, src, b.sendNow, expect)
	}
	if err != nil {
		return none, err
	}
	if b.shareReplyVisible {
		markShareReply(ctx, rt.Store, id, out.MessageID)
	}
	return out, nil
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
