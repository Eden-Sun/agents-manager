package claudeapi

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strings"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/services/ai/creditwatch"
)

const (
	GeminiOfficialHost = "generativelanguage.googleapis.com"
	GeminiOfficialBase = "https://generativelanguage.googleapis.com/v1beta/models"

	geminiResponseCap  = 8 * 1024 * 1024
	geminiErrorBodyCap = 4096
)

func geminiEndpoint(base, model string) string {
	if strings.TrimSpace(base) == "" {
		base = GeminiOfficialBase
	}
	return strings.TrimRight(base, "/") + "/" + strings.TrimSpace(model) + ":generateContent"
}

type GeminiClient struct {
	HTTP ports.APIHTTPPort
}

func officialGemini(endpoint string) bool {
	u, err := url.Parse(endpoint)
	return err == nil && u.User == nil && u.Fragment == "" && !strings.Contains(endpoint, "#") &&
		strings.EqualFold(u.Scheme, "https") && strings.EqualFold(u.Hostname(), GeminiOfficialHost) && (u.Port() == "" || u.Port() == "443")
}

func geminiModelOK(model string) bool {
	if len(model) > 64 || !strings.HasPrefix(model, "gemini-") {
		return false
	}
	for _, c := range model {
		if !(c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '.' || c == '-') {
			return false
		}
	}
	return true
}

func geminiThinkingLevel(effort string) string {
	switch strings.TrimSpace(effort) {
	case "medium":
		return "medium"
	case "high", "xhigh", "max":
		return "high"
	}
	return "low"
}

type geminiPart struct {
	Text    string `json:"text"`
	Thought bool   `json:"thought,omitempty"`
}

type geminiContent struct {
	Role  string       `json:"role,omitempty"`
	Parts []geminiPart `json:"parts"`
}

type geminiRequestBody struct {
	Contents          []geminiContent     `json:"contents"`
	SystemInstruction *geminiContent      `json:"systemInstruction,omitempty"`
	GenerationConfig  geminiGenerationCfg `json:"generationConfig"`
}

type geminiGenerationCfg struct {
	MaxOutputTokens *uint32           `json:"maxOutputTokens,omitempty"`
	ThinkingConfig  geminiThinkingCfg `json:"thinkingConfig"`
	ResponseMime    string            `json:"responseMimeType,omitempty"`
}

type geminiThinkingCfg struct {
	ThinkingLevel string `json:"thinkingLevel"`
}

type geminiUsageMeta struct {
	PromptTokenCount     int64 `json:"promptTokenCount"`
	CandidatesTokenCount int64 `json:"candidatesTokenCount"`
	ThoughtsTokenCount   int64 `json:"thoughtsTokenCount"`
}

type geminiCandidate struct {
	Content      geminiContent `json:"content"`
	FinishReason string        `json:"finishReason"`
}

type geminiReply struct {
	Candidates     []geminiCandidate `json:"candidates"`
	UsageMetadata  geminiUsageMeta   `json:"usageMetadata"`
	PromptFeedback struct {
		BlockReason string `json:"blockReason"`
	} `json:"promptFeedback"`
}

func (c GeminiClient) Send(ctx context.Context, r Request) (Outcome, *Usage, *Error) {
	out, usage, err := c.send(ctx, r)
	if err != nil {
		err.Provider = ProviderGemini
	}
	return out, usage, err
}

func (c GeminiClient) send(ctx context.Context, r Request) (Outcome, *Usage, *Error) {
	model := strings.TrimSpace(r.Model)
	if !officialGemini(r.Endpoint) || strings.TrimSpace(r.Key) == "" || !geminiModelOK(model) {
		return Outcome{}, nil, statusError(0)
	}
	if r.Format != nil {
		return Outcome{}, nil, statusError(http.StatusBadRequest)
	}
	req := geminiRequestBody{
		Contents:         []geminiContent{{Role: "user", Parts: []geminiPart{{Text: r.Prompt}}}},
		GenerationConfig: geminiGenerationCfg{ThinkingConfig: geminiThinkingCfg{ThinkingLevel: geminiThinkingLevel(r.Effort)}},
	}
	if r.System != nil && strings.TrimSpace(*r.System) != "" {
		req.SystemInstruction = &geminiContent{Parts: []geminiPart{{Text: *r.System}}}
	}
	if r.MaxTokens > 0 {
		m := r.MaxTokens
		req.GenerationConfig.MaxOutputTokens = &m
	}
	body, err := json.Marshal(req)
	if err != nil {
		return Outcome{}, nil, statusError(http.StatusBadRequest)
	}
	call, cancel := budget(ctx, r.Timeout)
	defer cancel()
	header := http.Header{}
	header.Set("x-goog-api-key", r.Key)
	res, err := post(call, c.HTTP, r.Endpoint, body, header)
	if err != nil {
		return Outcome{}, nil, transportError(ctx, call, err)
	}
	defer res.Body.Close()
	if res.StatusCode < 200 || res.StatusCode > 299 {
		raw, _ := io.ReadAll(io.LimitReader(res.Body, geminiErrorBodyCap))
		failure := GeminiFailure(res.StatusCode, res.Header.Get("Retry-After"), raw)
		slog.Warn("gemini api request failed", "status", res.StatusCode, "class", string(failure.Kind))
		return Outcome{}, nil, failure
	}
	raw, readErr := io.ReadAll(io.LimitReader(res.Body, geminiResponseCap+1))
	if readErr != nil {
		if ctx.Err() != nil {
			return Outcome{}, nil, &Error{Kind: KindCancelled}
		}
		return Outcome{}, nil, statusError(res.StatusCode)
	}
	if len(raw) > geminiResponseCap {
		return Outcome{}, nil, &Error{Kind: KindBadResponse, Detail: "response is too large"}
	}
	var reply geminiReply
	if json.Unmarshal(raw, &reply) != nil {
		return Outcome{}, nil, &Error{Kind: KindBadResponse, Detail: "unparsable response"}
	}
	in := reply.UsageMetadata.PromptTokenCount
	out := reply.UsageMetadata.CandidatesTokenCount + reply.UsageMetadata.ThoughtsTokenCount
	usage := &Usage{InputTokens: &in, OutputTokens: &out}
	if len(reply.Candidates) == 0 {
		detail := "no_candidates"
		if reply.PromptFeedback.BlockReason != "" {
			detail = "blocked"
		}
		return Outcome{}, usage, &Error{Kind: KindRejected, Status: 200, Detail: detail}
	}
	cand := reply.Candidates[0]
	switch cand.FinishReason {
	case "", "STOP":
	case "MAX_TOKENS":
		return Outcome{}, usage, &Error{Kind: KindRejected, Status: 200, Detail: "max_tokens"}
	default:
		return Outcome{}, usage, &Error{Kind: KindRejected, Status: 200, Detail: geminiFinishDetail(cand.FinishReason)}
	}
	var sb strings.Builder
	for _, p := range cand.Content.Parts {
		if p.Thought {
			continue
		}
		sb.WriteString(p.Text)
	}
	text := sb.String()
	if strings.TrimSpace(text) == "" {
		return Outcome{}, usage, &Error{Kind: KindRejected, Status: 200, Detail: "empty"}
	}
	creditwatch.RecordSuccess(creditwatch.ProviderGemini)
	return Outcome{Text: text, Model: model, StopReason: "end_turn", Usage: usage}, usage, nil
}

func GeminiFailure(status int, retryAfter string, body []byte) *Error {
	switch status {
	case http.StatusPaymentRequired:
		creditwatch.RecordExhausted(creditwatch.ProviderGemini)
		return &Error{Kind: KindNoCredits, Status: uint16(status)}
	case http.StatusTooManyRequests:
		return rateLimited(retryAfter)
	case http.StatusBadRequest:
		if bytes.Contains(body, []byte("API_KEY_INVALID")) {
			return &Error{Kind: KindAuth, Status: uint16(status)}
		}
	}
	return statusError(status)
}

func geminiFinishDetail(reason string) string {
	detail := strings.ToLower(reason)
	if len(detail) > 32 {
		return "rejected"
	}
	for _, c := range detail {
		if !(c >= 'a' && c <= 'z' || c == '_') {
			return "rejected"
		}
	}
	if detail == "" {
		return "rejected"
	}
	return detail
}
