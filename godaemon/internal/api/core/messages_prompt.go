package core

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"strings"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/auth"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/kinds"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/prompt"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/turnctl"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	sharecore "github.com/Eden-Sun/agents-manager/godaemon/internal/share/core"
)

const (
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
	expectResult, ack, sendNow, startIfStopped, queueIfBusy              bool
	clearDraft, submitDraft, shareReplyVisible                           bool
}

func init() {
	deps.RouteWrite(http.MethodPost, "/api/bots/{id}/prompt", Group, deps.UserAndBot, ready(promptBot))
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
	if strings.HasPrefix(t, turnctl.SendNowRequestPrefix) {
		return "", bad(label + " uses a reserved daemon prefix")
	}
	return t, nil
}

func badValue(body map[string]any) *ports.LcError {
	return &ports.LcError{Kind: ports.LcBadValue, Body: body}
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
	p := principal(r)
	if p.Kind != auth.User {
		if gap := rt.botPromptGap(r.URL.Path); gap != "" {
			slog.Info("bot prompt stays on Rust: the Go path is not fully wired", "path", r.URL.Path, "missing", gap)
			deps.Proxy(w, r)
			return
		}
	}
	b, attachments, quote, ok := decodePrompt(w, r)
	if !ok {
		return
	}
	out, err := runPrompt(r.Context(), rt, r.Header, p, r.PathValue("id"), b, attachments, quote)
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, out.status, out.body)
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
