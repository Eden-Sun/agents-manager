package openai

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/apibot/core"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/judge"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/serdejson"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/services/ai/creditwatch"
)

const (
	ID               = "openai"
	OfficialHost     = "api.openai.com"
	OfficialEndpoint = "https://api.openai.com/v1/responses"

	roleUser        = "user"
	roleItem        = "item"
	roleToolResults = "tool_results"
	serviceTier     = "standard"
	stopCompleted   = "completed"
	stopRefusal     = "refusal"
	stopMaxOutput   = "incomplete:max_output_tokens"

	maxErrorBodyBytes = 4096
)

func toolSpecs() []ToolSpec {
	return []ToolSpec{
		{
			Name:        "bash",
			Description: "Run a shell command in the bot's workspace and return its output.",
			Parameters: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"command": map[string]any{"type": "string"},
				},
				"required": []any{"command"},
			},
		},
		{
			Name:        "str_replace_based_edit_tool",
			Description: "View, create or edit a text file. `command` is one of view, create, str_replace, insert.",
			Parameters: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"command":     map[string]any{"type": "string", "enum": []any{"view", "create", "str_replace", "insert"}},
					"path":        map[string]any{"type": "string"},
					"file_text":   map[string]any{"type": "string"},
					"old_str":     map[string]any{"type": "string"},
					"new_str":     map[string]any{"type": "string"},
					"insert_line": map[string]any{"type": "integer"},
					"view_range":  map[string]any{"type": "array", "items": map[string]any{"type": "integer"}},
				},
				"required": []any{"command", "path"},
			},
		},
	}
}

func inputItems(transcript []core.Message) ([]InputItem, error) {
	bad := func(why string) error {
		return &CodecError{Kind: ErrBadReplayItem, Detail: why}
	}
	items := make([]InputItem, 0, len(transcript))
	for _, entry := range transcript {
		switch entry.Role {
		case roleUser:
			text, ok := entry.Content.(string)
			if !ok {
				return nil, bad("user entry is not text")
			}
			items = append(items, UserInput(text))
		case roleItem:
			ri, err := NewReplayItem(entry.Content)
			if err != nil {
				return nil, err
			}
			items = append(items, ReplayInput(ri))
		case roleToolResults:
			results, ok := memberValue(entry.Content, "results").([]any)
			if !ok {
				return nil, bad("tool results entry without results")
			}
			for _, result := range results {
				callID, ok := memberString(result, "call_id")
				if !ok || callID == "" {
					return nil, bad("tool result without call_id")
				}
				output, ok := memberString(result, "output")
				if !ok {
					return nil, bad("tool result without output")
				}
				items = append(items, ToolOutputInput(callID, output))
			}
			if note, ok := memberString(entry.Content, "note"); ok {
				items = append(items, UserInput(note))
			}
		default:
			return nil, bad("transcript entry is not an OpenAI item")
		}
	}
	return items, nil
}

func extractToolCalls(resp core.Response) ([]core.ToolCall, string) {
	var calls []core.ToolCall
	seen := make(map[string]struct{})
	for _, item := range resp.Content {
		t, _ := memberString(item, "type")
		switch t {
		case "function_call":
			callID, ok := memberString(item, "call_id")
			if !ok || callID == "" {
				return nil, "function_call without call_id"
			}
			name, ok := memberString(item, "name")
			if !ok {
				return nil, "function_call without name"
			}
			if _, dup := seen[callID]; dup {
				return nil, "duplicate call_id"
			}
			seen[callID] = struct{}{}
			if !slices.Contains(core.ClientToolNames, name) {
				return nil, "unsupported tool"
			}
			rawArgs, _ := memberString(item, "arguments")
			decoded, err := serdejson.DecodeAny(rawArgs)
			if err != nil {
				return nil, "tool arguments are not JSON"
			}
			obj, ok := decoded.(map[string]any)
			if !ok {
				return nil, "tool arguments are not an object"
			}
			calls = append(calls, core.ToolCall{ID: callID, Name: name, Input: obj})
		case "message", "reasoning":
		default:
			return nil, "unsupported output item"
		}
	}
	if resp.StopReason != stopCompleted && len(calls) > 0 {
		return nil, "tool call in a response that did not complete"
	}
	return calls, ""
}

type OpenAiCodec struct{}

var _ core.Codec = OpenAiCodec{}

func (OpenAiCodec) Accept(state *core.State, response core.Response) (core.TurnOutput, error) {
	if state == nil {
		return core.TurnOutput{}, core.ErrInvalidResponse
	}
	calls, why := extractToolCalls(response)
	if why != "" {
		return core.TurnOutput{}, core.ErrInvalidResponse
	}
	if len(calls) > core.MaxToolCallsPerResponse {
		return core.TurnOutput{}, core.ErrInvalidResponse
	}
	for _, c := range calls {
		if _, done := state.CompletedToolIDs[c.ID]; done {
			return core.TurnOutput{}, core.ErrInvalidResponse
		}
	}
	entries := make([]core.Message, 0, len(response.Content))
	for _, item := range response.Content {
		if _, err := NewReplayItem(item); err != nil {
			return core.TurnOutput{}, core.ErrInvalidResponse
		}
		entries = append(entries, core.Message{Role: roleItem, Content: item})
	}
	var stop core.StopReason
	switch response.StopReason {
	case stopCompleted:
		stop = core.StopReason{Kind: core.StopEndTurn}
	case stopRefusal:
		stop = core.StopReason{Kind: core.StopRefusal}
	case stopMaxOutput:
		stop = core.StopReason{Kind: core.StopMaxTokens}
	default:
		stop = core.StopReason{Kind: core.StopOther, Other: response.StopReason}
	}
	state.Messages = append(state.Messages, entries...)
	state.Responses = append(state.Responses, response)
	return core.TurnOutput{Calls: calls, Stop: stop}, nil
}

func (OpenAiCodec) PutToolResults(state *core.State, results []core.ToolResult, note *string, replaceLast bool) {
	encoded := make([]any, 0, len(results))
	for _, r := range results {
		encoded = append(encoded, map[string]any{
			"call_id":  r.CallID,
			"output":   r.Output,
			"is_error": r.IsError,
		})
	}
	content := map[string]any{"results": encoded}
	if note != nil {
		content["note"] = *note
	}
	if replaceLast {
		state.Messages[len(state.Messages)-1].Content = content
		return
	}
	state.Messages = append(state.Messages, core.Message{Role: roleToolResults, Content: content})
}

func (OpenAiCodec) AppendNote(state *core.State, note string) {
	if len(state.Messages) == 0 {
		return
	}
	last := &state.Messages[len(state.Messages)-1]
	if last.Role != roleToolResults {
		return
	}
	obj, ok := last.Content.(map[string]any)
	if !ok {
		return
	}
	if existing, ok := obj["note"].(string); ok {
		obj["note"] = existing + "\n" + note
	} else {
		obj["note"] = note
	}
}

func (OpenAiCodec) PruneAfterCompaction(_ *core.State) {}

func (OpenAiCodec) UnpairedToolCalls(state *core.State) ([]string, error) {
	var declared []string
	returned := make(map[string]struct{})
	for _, entry := range state.Messages {
		switch entry.Role {
		case roleItem:
			if t, _ := memberString(entry.Content, "type"); t == "function_call" {
				cid, ok := memberString(entry.Content, "call_id")
				if !ok || cid == "" {
					return nil, errors.New("function_call without call_id")
				}
				declared = append(declared, cid)
			}
		case roleToolResults:
			results, ok := memberValue(entry.Content, "results").([]any)
			if !ok {
				return nil, errors.New("tool_results without results array")
			}
			for _, result := range results {
				cid, ok := memberString(result, "call_id")
				if !ok {
					return nil, errors.New("tool result without call_id")
				}
				returned[cid] = struct{}{}
			}
		case roleUser:
		default:
			return nil, errors.New("unexpected transcript role")
		}
	}
	var out []string
	for _, id := range declared {
		if _, ok := returned[id]; !ok {
			out = append(out, id)
		}
	}
	return out, nil
}

func (c OpenAiCodec) SettleUnpairedToolCalls(state *core.State, note string) int {
	unpaired, err := c.UnpairedToolCalls(state)
	if err != nil || len(unpaired) == 0 {
		return 0
	}
	added := make([]any, 0, len(unpaired))
	for _, id := range unpaired {
		added = append(added, map[string]any{
			"call_id":  id,
			"output":   note,
			"is_error": true,
		})
	}
	if state.CompletedToolIDs == nil {
		state.CompletedToolIDs = make(map[string]struct{})
	}
	merged := false
	if n := len(state.Messages); n > 0 && state.Messages[n-1].Role == roleToolResults {
		if obj, ok := state.Messages[n-1].Content.(map[string]any); ok {
			if results, ok := obj["results"].([]any); ok {
				obj["results"] = append(results, added...)
				merged = true
			}
		}
	}
	if !merged {
		state.Messages = append(state.Messages, core.Message{
			Role:    roleToolResults,
			Content: map[string]any{"results": added},
		})
	}
	for _, id := range unpaired {
		state.CompletedToolIDs[id] = struct{}{}
	}
	return len(unpaired)
}

func (OpenAiCodec) VisibleText(response core.Response) string {
	var text strings.Builder
	for _, item := range response.Content {
		if t, _ := memberString(item, "type"); t != "message" {
			continue
		}
		parts, _ := memberValue(item, "content").([]any)
		for _, part := range parts {
			pt, _ := memberString(part, "type")
			switch pt {
			case "output_text":
				if s, ok := memberString(part, "text"); ok {
					text.WriteString(s)
				}
			case "refusal":
				if s, ok := memberString(part, "refusal"); ok {
					text.WriteString(s)
				}
			}
		}
	}
	return text.String()
}

type OpenAiRequest struct {
	wire            []byte
	hash            string
	model           string
	maxOutputTokens uint64
	inputBound      uint64
}

func (r *OpenAiRequest) Wire() []byte            { return slices.Clone(r.wire) }
func (r *OpenAiRequest) Hash() string            { return r.hash }
func (r *OpenAiRequest) Speed() string           { return serviceTier }
func (r *OpenAiRequest) Model() string           { return r.model }
func (r *OpenAiRequest) InputTokenBound() uint64 { return r.inputBound }
func (r OpenAiRequest) String() string           { return "<private>" }
func (r OpenAiRequest) GoString() string         { return "<private>" }
func (r OpenAiRequest) LogValue() slog.Value     { return slog.StringValue("<private>") }

func openAiRequestOf(req core.QuotedRequest) (*OpenAiRequest, error) {
	if req == nil {
		return nil, &core.QuoteError{Kind: core.QuoteInvalidRequest}
	}
	r, ok := req.(*OpenAiRequest)
	if !ok || r == nil {
		return nil, &core.QuoteError{Kind: core.QuoteInvalidRequest}
	}
	return r, nil
}

func usageOf(resp core.Response) (Usage, error) {
	u, ok := resp.Usage.(map[string]any)
	if !ok {
		return Usage{}, &core.QuoteError{Kind: core.QuoteUntrustedUsage}
	}
	field := func(key string) (uint64, error) {
		val, ok := asUint64(u[key])
		if !ok {
			return 0, &core.QuoteError{Kind: core.QuoteUntrustedUsage}
		}
		return val, nil
	}
	in, err := field("input_tokens")
	if err != nil {
		return Usage{}, err
	}
	cached, err := field("cached_tokens")
	if err != nil {
		return Usage{}, err
	}
	cw, err := field("cache_write_tokens")
	if err != nil {
		return Usage{}, err
	}
	cw12, err := field("cache_write_12h_tokens")
	if err != nil {
		return Usage{}, err
	}
	out, err := field("output_tokens")
	if err != nil {
		return Usage{}, err
	}
	reasoning, err := field("reasoning_tokens")
	if err != nil {
		return Usage{}, err
	}
	if cached > math.MaxUint64-cw || cached+cw > in || cw12 > cw || reasoning > out {
		return Usage{}, &core.QuoteError{Kind: core.QuoteUntrustedUsage}
	}
	return Usage{
		InputTokens:         in,
		CachedTokens:        cached,
		CacheWriteTokens:    cw,
		CacheWrite12hTokens: cw12,
		OutputTokens:        out,
		ReasoningTokens:     reasoning,
	}, nil
}

func modelMatches(requested, upstream string) bool {
	if upstream == requested {
		return true
	}
	rest, ok := strings.CutPrefix(upstream, requested)
	return ok && strings.HasPrefix(rest, "-")
}

func usageValue(u Usage, tier *string) map[string]any {
	var tierVal any
	if tier != nil {
		tierVal = *tier
	}
	return map[string]any{
		"input_tokens":           u.InputTokens,
		"cached_tokens":          u.CachedTokens,
		"cache_write_tokens":     u.CacheWriteTokens,
		"cache_write_12h_tokens": u.CacheWrite12hTokens,
		"output_tokens":          u.OutputTokens,
		"reasoning_tokens":       u.ReasoningTokens,
		"service_tier":           tierVal,
	}
}

type OpenAiQuote struct{}

var _ core.QuoteProvider = OpenAiQuote{}

func (OpenAiQuote) Reserve(request core.QuotedRequest) (core.ReservationQuote, error) {
	req, err := openAiRequestOf(request)
	if err != nil {
		return core.ReservationQuote{}, err
	}
	table, ok := FindPriceTable(req.model)
	if !ok {
		return core.ReservationQuote{}, &core.QuoteError{Kind: core.QuoteUnapproved}
	}
	bound, err := QuoteUpperBound(req.model, req.inputBound, req.maxOutputTokens)
	if err != nil {
		var pe *PriceError
		if errors.As(err, &pe) && pe.Kind == PriceUnknownModel {
			return core.ReservationQuote{}, &core.QuoteError{Kind: core.QuoteUnapproved}
		}
		return core.ReservationQuote{}, &core.QuoteError{Kind: core.QuoteInvalidRequest}
	}
	if bound > math.MaxInt64 {
		return core.ReservationQuote{}, &core.QuoteError{Kind: core.QuoteInvalidRequest}
	}
	reserved := int64(bound)
	if reserved < 1 {
		reserved = 1
	}
	return core.ReservationQuote{
		ReservedMicrousd: reserved,
		PricingVersion:   fmt.Sprintf("%s-%s-%s", table.Model, serviceTier, table.EffectiveDate),
	}, nil
}

func (OpenAiQuote) Settle(request core.QuotedRequest, response core.Response) (core.UsageQuote, error) {
	req, err := openAiRequestOf(request)
	if err != nil {
		return core.UsageQuote{}, err
	}
	if _, ok := FindPriceTable(req.model); !ok {
		return core.UsageQuote{}, &core.QuoteError{Kind: core.QuoteUnapproved}
	}
	if response.Model != req.model {
		return core.UsageQuote{}, &core.QuoteError{Kind: core.QuoteUntrustedUsage}
	}
	usage, err := usageOf(response)
	if err != nil {
		return core.UsageQuote{}, err
	}
	if usage.InputTokens > req.inputBound || usage.OutputTokens > req.maxOutputTokens {
		return core.UsageQuote{}, &core.QuoteError{Kind: core.QuoteUntrustedUsage}
	}
	var tier *string
	if t, ok := memberString(response.Usage, "service_tier"); ok {
		tier = &t
	}
	cost, err := Settle(req.model, usage, tier)
	if err != nil || cost > math.MaxInt64 {
		return core.UsageQuote{}, &core.QuoteError{Kind: core.QuoteUntrustedUsage}
	}
	actual := serviceTier
	return core.UsageQuote{
		EstimatedMicrousd: int64(cost),
		ActualSpeed:       &actual,
	}, nil
}

func ScrubError(e *core.APIError, key string) *core.APIError {
	trimmed := strings.TrimSpace(key)
	if e == nil || trimmed == "" {
		return e
	}
	clean := func(p *string) *string {
		if p == nil {
			return nil
		}
		v := strings.ReplaceAll(*p, trimmed, judge.Redacted)
		return &v
	}
	cp := *e
	switch e.Code {
	case core.CodeHTTP:
		cp.Kind = clean(e.Kind)
		cp.Message = clean(e.Message)
		cp.RequestID = clean(e.RequestID)
	case core.CodeStreamAborted:
		cp.Kind = clean(e.Kind)
		cp.Message = clean(e.Message)
	case core.CodeInvalidResponseDetail:
		cp.Detail = strings.ReplaceAll(e.Detail, trimmed, judge.Redacted)
	case core.CodeInvalidRequest, core.CodeCancelled, core.CodeTimeout, core.CodeTransportUnknown,
		core.CodeRateLimited, core.CodeTooLarge, core.CodeInvalidResponse:
		return e
	default:
		return e
	}
	return &cp
}

func truncRunes(s string, max int) string {
	if max <= 0 {
		return ""
	}
	n := 0
	for i := range s {
		if n == max {
			return s[:i]
		}
		n++
	}
	return s
}

func nonEmptyPtr(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

func buildHTTPError(status int, body string, retryAfter, requestID *string) *core.APIError {
	var parsed any
	if v, err := serdejson.DecodeAny(body); err == nil {
		parsed = v
	}
	var msgPtr *string
	if m, ok := pointerString(parsed, "error", "message"); ok {
		masked := truncRunes(judge.Mask(m), 500)
		msgPtr = nonEmptyPtr(masked)
	}
	var codePtr *string
	if c, ok := pointerString(parsed, "error", "code"); ok {
		codePtr = nonEmptyPtr(c)
	}
	cls := ClassifyHTTP(status, body, retryAfter)
	switch cls.Kind {
	case ErrClassRateLimited:
		return &core.APIError{Code: core.CodeRateLimited, RetryAfterSecs: cls.RetryAfterSecs}
	case ErrClassInsufficientQuota:
		k := "insufficient_quota"
		msg := "OpenAI 沒有餘額，請儲值"
		return &core.APIError{Code: core.CodeHTTP, Status: uint16(status), Kind: &k, Message: &msg, RequestID: requestID}
	case ErrClassAuth:
		k := "authentication_error"
		return &core.APIError{Code: core.CodeHTTP, Status: uint16(status), Kind: &k, Message: msgPtr, RequestID: requestID}
	case ErrClassPermission:
		k := "permission_error"
		return &core.APIError{Code: core.CodeHTTP, Status: uint16(status), Kind: &k, Message: msgPtr, RequestID: requestID}
	case ErrClassModelRejected, ErrClassInvalidRequest:
		return &core.APIError{Code: core.CodeHTTP, Status: uint16(status), Kind: nonEmptyPtr(cls.Code), Message: msgPtr, RequestID: requestID}
	case ErrClassUnknown:
		return &core.APIError{Code: core.CodeHTTP, Status: uint16(status), Kind: codePtr, Message: msgPtr, RequestID: requestID}
	default:
		return &core.APIError{Code: core.CodeHTTP, Status: uint16(status), Kind: codePtr, Message: msgPtr, RequestID: requestID}
	}
}

func mapCodecError(err error) *core.APIError {
	var ce *CodecError
	if errors.As(err, &ce) && ce.Kind == ErrMissingUsage {
		return &core.APIError{Code: core.CodeInvalidResponseDetail, Detail: "openai response completed without usage"}
	}
	return &core.APIError{Code: core.CodeInvalidResponse}
}

func Configured(cfg config.OpenAICfg, keyStatus func(string) error) error {
	if !cfg.Enabled {
		return errors.New("[openai_api] enabled 沒有開")
	}
	if keyStatus == nil {
		return errors.New("key status checker unavailable")
	}
	return keyStatus(cfg.KeyFile)
}

type ProviderInitErrorKind int

const (
	InitExtras ProviderInitErrorKind = iota + 1
	InitMaxOutputTokens
	InitUnsupportedModel
	InitUnsupportedEffort
	InitNoPriceTable
)

type ProviderInitError struct {
	Kind   ProviderInitErrorKind
	Model  string
	Effort string
}

func (e *ProviderInitError) Reason() string {
	switch e.Kind {
	case InitExtras:
		return "extras_unsupported"
	case InitMaxOutputTokens:
		return "max_output_tokens_zero"
	case InitUnsupportedModel:
		return "unsupported_model"
	case InitUnsupportedEffort:
		return "unsupported_effort"
	case InitNoPriceTable:
		return "no_price_table"
	default:
		return "init_error"
	}
}

func (e ProviderInitError) String() string {
	return fmt.Sprintf("ProviderInitError { kind: %d, reason: %s, model: %s, effort: %s }",
		e.Kind, e.Reason(), core.SafeLabel(e.Model), core.SafeLabel(e.Effort))
}

func (e ProviderInitError) GoString() string { return "openai." + e.String() }

func (e ProviderInitError) LogValue() slog.Value { return slog.StringValue(e.String()) }

func (p OpenAiProvider) String() string {
	return fmt.Sprintf("OpenAiProvider { model: %s, effort: %s, max_output_tokens: %d }",
		core.SafeLabel(p.model), core.SafeLabel(p.effort), p.maxOutputTokens)
}

func (p OpenAiProvider) GoString() string { return "openai." + p.String() }

func (p OpenAiProvider) LogValue() slog.Value { return slog.StringValue(p.String()) }

func (e *ProviderInitError) Error() string {
	return e.Reason()
}

func (e *ProviderInitError) Is(target error) bool {
	o, ok := target.(*ProviderInitError)
	return ok && e.Kind == o.Kind
}

type OpenAiProvider struct {
	model           string
	effort          string
	maxOutputTokens uint64
	quoteProvider   core.QuoteProvider
	httpClient      ports.APIHTTPPort
	clock           ports.Clock
}

var _ core.Provider = (*OpenAiProvider)(nil)

func NewProvider(options core.SessionOptions, quoteProvider core.QuoteProvider, httpClient ports.APIHTTPPort, clock ports.Clock) (*OpenAiProvider, error) {
	if options.Extras != nil {
		return nil, &ProviderInitError{Kind: InitExtras}
	}
	if options.MaxOutputTokens == 0 {
		return nil, &ProviderInitError{Kind: InitMaxOutputTokens}
	}
	reqEffort := options.Effort
	effort, err := ResolveEffort(options.Model, &reqEffort)
	if err != nil {
		var ce *CodecError
		if errors.As(err, &ce) && ce.Kind == ErrUnsupportedEffort {
			return nil, &ProviderInitError{Kind: InitUnsupportedEffort, Model: ce.Model, Effort: ce.Effort}
		}
		return nil, &ProviderInitError{Kind: InitUnsupportedModel, Model: options.Model}
	}
	if _, ok := FindPriceTable(options.Model); !ok {
		return nil, &ProviderInitError{Kind: InitNoPriceTable, Model: options.Model}
	}
	if quoteProvider == nil {
		quoteProvider = OpenAiQuote{}
	}
	if httpClient == nil {
		httpClient = core.NewLiveHTTP()
	}
	if clock == nil {
		clock = core.NewLiveClock()
	}
	return &OpenAiProvider{
		model:           options.Model,
		effort:          effort,
		maxOutputTokens: uint64(options.MaxOutputTokens),
		quoteProvider:   quoteProvider,
		httpClient:      httpClient,
		clock:           clock,
	}, nil
}

func (p *OpenAiProvider) ID() string                        { return ID }
func (p *OpenAiProvider) Codec() core.Codec                 { return OpenAiCodec{} }
func (p *OpenAiProvider) Model() string                     { return p.model }
func (p *OpenAiProvider) Effort() string                    { return p.effort }
func (p *OpenAiProvider) OfficialEndpoint() string          { return OfficialEndpoint }
func (p *OpenAiProvider) QuoteProvider() core.QuoteProvider { return p.quoteProvider }

func (p *OpenAiProvider) LowerEffort(effort string) string {
	list, ok := EffortsForModel(p.model)
	if !ok {
		return effort
	}
	for i, e := range list {
		if e == effort {
			if i > 0 {
				return list[i-1]
			}
			return effort
		}
	}
	return effort
}

func (p *OpenAiProvider) RequestFor(effort string, system any, transcript []core.Message) (Request, error) {
	if len(transcript) == 0 {
		return Request{}, &core.QuoteError{Kind: core.QuoteInvalidRequest}
	}
	var instructions string
	if s, ok := system.(string); ok {
		instructions = s
	} else {
		enc, err := serdejson.MarshalString(system)
		if err != nil {
			return Request{}, &core.QuoteError{Kind: core.QuoteInvalidRequest}
		}
		instructions = enc
	}
	items, err := inputItems(transcript)
	if err != nil {
		return Request{}, &core.QuoteError{Kind: core.QuoteInvalidRequest}
	}
	e := effort
	return Request{
		Model:           p.model,
		Instructions:    instructions,
		Input:           items,
		Tools:           toolSpecs(),
		Effort:          &e,
		MaxOutputTokens: p.maxOutputTokens,
	}, nil
}

func (p *OpenAiProvider) Encode(effort string, system any, transcript []core.Message, _ *core.Response) (core.QuotedRequest, error) {
	req, err := p.RequestFor(effort, system, transcript)
	if err != nil {
		return nil, err
	}
	wire, err := req.Body()
	if err != nil {
		return nil, &core.QuoteError{Kind: core.QuoteInvalidRequest}
	}
	sum := sha256.Sum256(wire)
	hash := fmt.Sprintf("%x", sum)
	bound, err := InputTokenBound(p.model, len(wire))
	if err != nil {
		return nil, &core.QuoteError{Kind: core.QuoteInvalidRequest}
	}
	return &OpenAiRequest{
		wire:            wire,
		hash:            hash,
		model:           p.model,
		maxOutputTokens: p.maxOutputTokens,
		inputBound:      bound,
	}, nil
}

func (p *OpenAiProvider) RunningCostMicrousd(_ core.StreamProgress) *int64 {
	return nil
}

func (p *OpenAiProvider) UsageProblem(request core.QuotedRequest, response core.Response) *string {
	req, err := openAiRequestOf(request)
	if err != nil {
		return nil
	}
	if response.Model != req.model {
		msg := fmt.Sprintf("回應模型與請求不符：%s != %s", response.Model, req.model)
		return &msg
	}
	if response.Usage == nil {
		msg := "回應沒有帶用量（usage），費用未知"
		return &msg
	}
	if tier, ok := memberString(response.Usage, "service_tier"); ok && !IsStandardTier(&tier) {
		msg := fmt.Sprintf("回應的 service tier（%s）不是標準層級，沒有核准的價", tier)
		return &msg
	}
	usage, err := usageOf(response)
	if err != nil {
		msg := "用量欄位缺漏或互相矛盾"
		return &msg
	}
	if usage.InputTokens > req.inputBound {
		msg := fmt.Sprintf("輸入 token (%d) 超出請求的上界 (%d)", usage.InputTokens, req.inputBound)
		return &msg
	}
	if usage.OutputTokens > req.maxOutputTokens {
		msg := fmt.Sprintf("輸出 token (%d) 超出 max_output_tokens (%d)", usage.OutputTokens, req.maxOutputTokens)
		return &msg
	}
	return nil
}

func (p *OpenAiProvider) DefinitiveRejection(err error) bool {
	var ae *core.APIError
	if !errors.As(err, &ae) {
		return false
	}
	switch ae.Code {
	case core.CodeRateLimited:
		return true
	case core.CodeHTTP:
		return ae.Status >= 400 && ae.Status < 500 && ae.Status != 408 && ae.Status != 409 && ae.Status != 425
	case core.CodeInvalidRequest, core.CodeCancelled, core.CodeTimeout, core.CodeTransportUnknown,
		core.CodeStreamAborted, core.CodeTooLarge, core.CodeInvalidResponse, core.CodeInvalidResponseDetail:
		return false
	default:
		return false
	}
}

func (p *OpenAiProvider) InvalidContentReason(response core.Response, durable *core.State) *string {
	if response.Model != p.model {
		msg := fmt.Sprintf("response model %s != requested %s", response.Model, p.model)
		return &msg
	}
	calls, why := extractToolCalls(response)
	if why != "" {
		msg := "tool calls: " + why
		return &msg
	}
	if len(calls) > core.MaxToolCallsPerResponse {
		msg := fmt.Sprintf("too many tool calls: %d", len(calls))
		return &msg
	}
	if durable != nil {
		for _, c := range calls {
			if _, done := durable.CompletedToolIDs[c.ID]; done {
				msg := "tool id already completed: " + c.ID
				return &msg
			}
		}
	}
	return nil
}

func (p *OpenAiProvider) CheckpointMatchesModel(state *core.State) bool {
	if state == nil || state.ProviderID() != ID {
		return false
	}
	for _, r := range state.Responses {
		if _, ok := EffortsForModel(r.Model); !ok {
			return false
		}
	}
	return true
}

func validateEndpoint(endpoint string) bool {
	if endpoint == "" || strings.Contains(endpoint, "#") {
		return false
	}
	u, err := url.Parse(endpoint)
	if err != nil || u.User != nil || u.Opaque != "" {
		return false
	}
	return u.Scheme == "https" && (u.Host == OfficialHost || u.Host == OfficialHost+":443")
}

func (p *OpenAiProvider) Send(ctx context.Context, transport core.Transport, request core.QuotedRequest, progress func(core.StreamProgress)) (core.Response, error) {
	resp, err := p.sendInner(ctx, transport, request, progress)
	if err == nil {
		creditwatch.RecordSuccess(creditwatch.ProviderOpenAI)
		return resp, nil
	}
	if err != nil {
		var ae *core.APIError
		if errors.As(err, &ae) {
			scrubbed := ScrubError(ae, transport.Key)
			if scrubbed != nil && scrubbed.Kind != nil && (*scrubbed.Kind == "insufficient_quota" || *scrubbed.Kind == "credit_balance_exhausted") {
				creditwatch.RecordExhausted(creditwatch.ProviderOpenAI)
			}
			if scrubbed != nil && scrubbed.Code == core.CodeHTTP {
				kindVal := ""
				if scrubbed.Kind != nil {
					kindVal = judge.Mask(*scrubbed.Kind)
				}
				reqIDVal := ""
				if scrubbed.RequestID != nil {
					reqIDVal = judge.Mask(*scrubbed.RequestID)
				}
				slog.Warn("openai api http error response",
					"status", scrubbed.Status,
					"kind", kindVal,
					"has_kind", scrubbed.Kind != nil,
					"request_id", reqIDVal,
					"has_request_id", scrubbed.RequestID != nil,
				)
			}
			return core.Response{}, scrubbed
		}
		return core.Response{}, err
	}
	return resp, nil
}

func isTimeoutError(err error) bool {
	if errors.Is(err, context.DeadlineExceeded) {
		return true
	}
	var ne net.Error
	return errors.As(err, &ne) && ne.Timeout()
}

func trimmedHeader(h http.Header, name string) *string {
	if h == nil {
		return nil
	}
	v := strings.TrimSpace(h.Get(name))
	if v == "" {
		return nil
	}
	return &v
}

func (p *OpenAiProvider) sendInner(ctx context.Context, transport core.Transport, request core.QuotedRequest, progress func(core.StreamProgress)) (core.Response, error) {
	req, err := openAiRequestOf(request)
	if err != nil {
		return core.Response{}, &core.APIError{Code: core.CodeInvalidRequest}
	}
	if strings.TrimSpace(transport.Key) == "" || transport.Timeout <= 0 || transport.MaxResponseBytes < 1 || transport.MaxResponseBytes > core.MaxResponseCap {
		return core.Response{}, &core.APIError{Code: core.CodeInvalidRequest}
	}
	if !validateEndpoint(transport.Endpoint) {
		return core.Response{}, &core.APIError{Code: core.CodeInvalidRequest}
	}
	if ctx.Err() != nil {
		return core.Response{}, &core.APIError{Code: core.CodeCancelled}
	}
	opCtx, cancel := context.WithTimeout(ctx, transport.Timeout)
	defer cancel()

	httpReq, err := http.NewRequestWithContext(opCtx, http.MethodPost, transport.Endpoint, bytes.NewReader(slices.Clone(req.wire)))
	if err != nil {
		return core.Response{}, &core.APIError{Code: core.CodeInvalidRequest}
	}
	httpReq.Header.Set("Authorization", "Bearer "+transport.Key)
	httpReq.Header.Set("Content-Type", "application/json")
	httpReq.Header.Set("Accept", "text/event-stream")

	resp, err := p.httpClient.RoundTrip(httpReq)
	if err != nil {
		if ctx.Err() != nil {
			return core.Response{}, &core.APIError{Code: core.CodeCancelled}
		}
		if isTimeoutError(err) || opCtx.Err() != nil {
			return core.Response{}, &core.APIError{Code: core.CodeTimeout}
		}
		return core.Response{}, &core.APIError{Code: core.CodeTransportUnknown}
	}
	defer resp.Body.Close()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		retryAfter := trimmedHeader(resp.Header, "Retry-After")
		requestID := trimmedHeader(resp.Header, "X-Request-Id")
		errBody, _ := io.ReadAll(io.LimitReader(resp.Body, maxErrorBodyBytes))
		return core.Response{}, buildHTTPError(resp.StatusCode, string(errBody), retryAfter, requestID)
	}

	assembler := NewResponseAssembler()
	var shown core.StreamProgress
	clk := p.clock
	if clk == nil {
		clk = core.NewLiveClock()
	}
	lastReport := clk.MonoNow()
	total := 0
	buf := make([]byte, 32*1024)
	for {
		n, readErr := resp.Body.Read(buf)
		if n > 0 {
			total += n
			if total > transport.MaxResponseBytes {
				return core.Response{}, &core.APIError{Code: core.CodeTooLarge}
			}
			updates, feedErr := assembler.Feed(buf[:n])
			if feedErr != nil {
				return core.Response{}, mapCodecError(feedErr)
			}
			if progress != nil {
				for _, u := range updates {
					switch u.Kind {
					case UpdateTextDelta:
						shown.GeneratedChars += utf8.RuneCountInString(u.Delta)
						shown.TextTail = core.PushTail(shown.TextTail, u.Delta)
					case UpdateActivity:
						shown.OtherBytes += u.Bytes
					}
				}
				if clk.Since(lastReport) >= core.ProgressInterval {
					lastReport = clk.MonoNow()
					progress(shown)
				}
			}
		}
		if readErr == io.EOF {
			break
		}
		if readErr != nil {
			if ctx.Err() != nil {
				return core.Response{}, &core.APIError{Code: core.CodeCancelled}
			}
			if isTimeoutError(readErr) || opCtx.Err() != nil {
				return core.Response{}, &core.APIError{Code: core.CodeTimeout}
			}
			return core.Response{}, &core.APIError{Code: core.CodeTransportUnknown}
		}
	}
	if ctx.Err() != nil {
		return core.Response{}, &core.APIError{Code: core.CodeCancelled}
	}
	outcome, err := assembler.Finish()
	if err != nil {
		return core.Response{}, mapCodecError(err)
	}
	var output ModelOutput
	var stopReason string
	switch outcome.Kind {
	case OutcomeCompleted:
		if outcome.Output == nil {
			return core.Response{}, &core.APIError{Code: core.CodeInvalidResponse}
		}
		output = *outcome.Output
		if output.Stop == StopRefusal {
			stopReason = stopRefusal
		} else {
			stopReason = stopCompleted
		}
	case OutcomeIncomplete:
		if outcome.Output == nil {
			return core.Response{}, &core.APIError{Code: core.CodeInvalidResponse}
		}
		output = *outcome.Output
		var reason string
		switch outcome.Reason.Kind {
		case IncompleteMaxOutputTokens:
			reason = "max_output_tokens"
		case IncompleteContentFilter:
			reason = "content_filter"
		case IncompleteOther:
			reason = outcome.Reason.Other
		default:
			reason = "unknown"
		}
		stopReason = "incomplete:" + reason
	case OutcomeFailed:
		masked := truncRunes(judge.Mask(outcome.Message), 500)
		if outcome.Class.Kind == ErrClassInsufficientQuota {
			msg := "OpenAI 沒有餘額，請儲值"
			return core.Response{}, &core.APIError{
				Code:    core.CodeStreamAborted,
				Kind:    nonEmptyPtr(outcome.Code),
				Message: &msg,
			}
		}
		return core.Response{}, &core.APIError{
			Code:    core.CodeStreamAborted,
			Kind:    nonEmptyPtr(outcome.Code),
			Message: nonEmptyPtr(masked),
		}
	case OutcomeTruncated:
		return core.Response{}, &core.APIError{Code: core.CodeTransportUnknown}
	default:
		return core.Response{}, &core.APIError{Code: core.CodeInvalidResponse}
	}

	upstreamModel := output.Model
	model := req.model
	if upstreamModel != nil && !modelMatches(req.model, *upstreamModel) {
		model = *upstreamModel
	}
	var usage any
	if output.UsageErr == nil {
		uv := usageValue(output.Usage, output.ServiceTier)
		if upstreamModel != nil {
			uv["upstream_model"] = *upstreamModel
		}
		usage = uv
	}
	content := make([]any, 0, len(output.Replay))
	for _, item := range output.Replay {
		content = append(content, item.ToCheckpointValue())
	}
	respID := ""
	if output.ResponseID != nil {
		respID = *output.ResponseID
	}
	return core.Response{
		ID:         respID,
		Model:      model,
		Content:    content,
		StopReason: stopReason,
		Usage:      usage,
	}, nil
}
