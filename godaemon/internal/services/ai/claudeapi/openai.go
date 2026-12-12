package claudeapi

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"math"
	"net/http"
	"net/url"
	"strings"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/apibot/openai"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/services/ai/creditwatch"
)

const (
	openAIResponseCap  = 8 * 1024 * 1024
	openAIErrorBodyCap = 4096
	openAIChunkBytes   = 32 * 1024
)

type OpenAIClient struct {
	HTTP ports.APIHTTPPort
}

func officialOpenAI(endpoint string) bool {
	u, err := url.Parse(endpoint)
	return err == nil && u.User == nil && u.Fragment == "" && !strings.Contains(endpoint, "#") &&
		strings.EqualFold(u.Scheme, "https") && strings.EqualFold(u.Hostname(), openai.OfficialHost) && (u.Port() == "" || u.Port() == "443")
}

func unusable(r Request, why string) Outcome {
	return Outcome{Model: r.Model, StopReason: why}
}

func classError(c openai.ErrorClass) *Error {
	switch c.Kind {
	case openai.ErrClassAuth:
		return statusError(http.StatusUnauthorized)
	case openai.ErrClassPermission:
		return statusError(http.StatusForbidden)
	case openai.ErrClassRateLimited:
		return &Error{Kind: KindRateLimited, RetryAfterSecs: c.RetryAfterSecs}
	case openai.ErrClassInsufficientQuota:
		return &Error{Kind: KindNoCredits, Status: http.StatusTooManyRequests}
	case openai.ErrClassModelRejected, openai.ErrClassInvalidRequest:
		return statusError(http.StatusBadRequest)
	case openai.ErrClassUnknown:
	}
	return statusError(http.StatusBadGateway)
}

func codecStop(err error) string {
	var codec *openai.CodecError
	if errors.As(err, &codec) && codec.Kind == openai.ErrMissingUsage {
		return "missing_usage"
	}
	return "protocol_error"
}

func useUsage(u openai.Usage) *Usage {
	n := func(v uint64) *int64 {
		if v > math.MaxInt64 {
			return nil
		}
		i := int64(v)
		return &i
	}
	return &Usage{InputTokens: n(u.OrdinaryInput()), OutputTokens: n(u.OutputTokens), CacheCreationInputTokens: n(u.CacheWriteTokens), CacheReadInputTokens: n(u.CachedTokens)}
}

func (c OpenAIClient) Send(ctx context.Context, r Request) (Outcome, *Usage, *Error) {
	out, usage, err := c.send(ctx, r)
	if err != nil {
		err.Provider = ProviderOpenAI
	}
	return out, usage, err
}

func (c OpenAIClient) send(ctx context.Context, r Request) (Outcome, *Usage, *Error) {
	if !officialOpenAI(r.Endpoint) || strings.TrimSpace(r.Key) == "" {
		return Outcome{}, nil, statusError(0)
	}
	if r.Format != nil {
		return Outcome{}, nil, statusError(http.StatusBadRequest)
	}
	request := openai.Request{Model: r.Model, Input: []openai.InputItem{openai.UserInput(r.Prompt)}, MaxOutputTokens: uint64(r.MaxTokens)}
	if r.System != nil {
		request.Instructions = *r.System
	}
	if effort := strings.TrimSpace(r.Effort); effort != "" {
		request.Effort = &effort
	}
	body, err := request.Body()
	if err != nil {
		return Outcome{}, nil, statusError(http.StatusBadRequest)
	}
	call, cancel := budget(ctx, r.Timeout)
	defer cancel()
	header := http.Header{}
	header.Set("Authorization", "Bearer "+r.Key)
	header.Set("Accept", "text/event-stream")
	res, err := post(call, c.HTTP, r.Endpoint, body, header)
	if err != nil {
		return Outcome{}, nil, transportError(ctx, call, err)
	}
	defer res.Body.Close()
	if res.StatusCode < 200 || res.StatusCode > 299 {
		raw, _ := io.ReadAll(io.LimitReader(res.Body, openAIErrorBodyCap))
		retryAfter := res.Header.Get("Retry-After")
		failure := statusError(res.StatusCode)
		switch openai.ClassifyHTTP(res.StatusCode, strings.ToValidUTF8(string(raw), "�"), &retryAfter).Kind {
		case openai.ErrClassInsufficientQuota:
			creditwatch.RecordExhausted(creditwatch.ProviderOpenAI)
			failure = &Error{Kind: KindNoCredits, Status: uint16(res.StatusCode)}
		case openai.ErrClassRateLimited:
			failure = rateLimited(retryAfter)
		case openai.ErrClassAuth, openai.ErrClassPermission, openai.ErrClassModelRejected, openai.ErrClassInvalidRequest, openai.ErrClassUnknown:
		}
		code, kind := openAIErrorCodes(raw)
		slog.Warn("openai api request failed", "status", res.StatusCode, "class", string(failure.Kind), "code", code, "type", kind)
		return Outcome{}, nil, failure
	}
	assembler := openai.NewResponseAssembler()
	chunk, total := make([]byte, openAIChunkBytes), 0
	for {
		n, readErr := res.Body.Read(chunk)
		if total += n; total > openAIResponseCap {
			return unusable(r, "response_too_large"), nil, nil
		}
		if n > 0 {
			if _, err := assembler.Feed(chunk[:n]); err != nil {
				return unusable(r, codecStop(err)), nil, nil
			}
		}
		if errors.Is(readErr, io.EOF) {
			break
		}
		if readErr != nil {
			return Outcome{}, nil, transportError(ctx, call, readErr)
		}
	}
	outcome, err := assembler.Finish()
	if err != nil {
		return unusable(r, codecStop(err)), nil, nil
	}
	return settleOpenAI(r, outcome)
}

func settleOpenAI(r Request, outcome openai.Outcome) (Outcome, *Usage, *Error) {
	stop := "end_turn"
	switch {
	case outcome.Kind == openai.OutcomeFailed:
		if outcome.Class.Kind == openai.ErrClassInsufficientQuota {
			creditwatch.RecordExhausted(creditwatch.ProviderOpenAI)
		}
		return Outcome{}, nil, classError(outcome.Class)
	case outcome.Kind == openai.OutcomeTruncated:
		return Outcome{}, nil, statusError(0)
	case outcome.Output == nil, outcome.Kind == openai.OutcomeIncomplete && outcome.Reason.Kind != openai.IncompleteMaxOutputTokens:
		return unusable(r, "incomplete"), nil, nil
	case outcome.Kind == openai.OutcomeIncomplete:
		stop = "max_tokens"
	case outcome.Output.Stop == openai.StopRefusal:
		stop = "refusal"
	}
	output := outcome.Output
	if output.UsageErr != nil {
		return unusable(r, "missing_usage"), nil, nil
	}
	if _, err := openai.Settle(r.Model, output.Usage, output.ServiceTier); err != nil || output.Usage.CacheWrite12hTokens > 0 {
		return unusable(r, "unpriced_usage"), nil, nil
	}
	text := output.Text
	if output.Refusal != nil && stop == "refusal" {
		text = *output.Refusal
	}
	creditwatch.RecordSuccess(creditwatch.ProviderOpenAI)
	return Outcome{Text: text, Model: r.Model, StopReason: stop, Usage: useUsage(output.Usage)}, nil, nil
}
