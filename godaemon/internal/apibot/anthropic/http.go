package anthropic

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/apibot/core"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/judge"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/serdejson"
)

const (
	errorBodyCap    = 4096
	errorMessageCap = 500
)

type Client struct {
	HTTP  ports.APIHTTPPort
	Clock ports.Clock
}

type ProgressFunc func(core.StreamProgress)

type MessagesRequest struct {
	core.Transport
	Options  core.Options
	System   any
	Messages []core.Message
}

type Envelope interface {
	Options() core.Options
	Messages() []core.Message
	BetaHeader() string
	Wire() []byte
}

type wire struct {
	core.Transport
	options     core.Options
	hasMessages bool
	beta        string
	body        []byte
	lenient     bool
	failedUsage *any
}

func fail(code core.ErrorCode) *core.APIError { return &core.APIError{Code: code} }

func (c Client) Complete(ctx context.Context, req MessagesRequest, progress ProgressFunc) (core.Response, error) {
	body, err := serdejson.Marshal(core.Request(req.Options, req.System, req.Messages))
	if err != nil {
		return core.Response{}, fail(core.CodeInvalidRequest)
	}
	return c.send(ctx, wire{
		Transport:   req.Transport,
		options:     req.Options,
		hasMessages: len(req.Messages) > 0,
		beta:        core.BetaHeader(req.Options, req.Messages),
		body:        body,
	}, progress)
}

func (c Client) CompleteEncoded(ctx context.Context, transport core.Transport, envelope Envelope, progress ProgressFunc) (core.Response, error) {
	return c.send(ctx, wire{
		Transport:   transport,
		options:     envelope.Options(),
		hasMessages: len(envelope.Messages()) > 0,
		beta:        envelope.BetaHeader(),
		body:        envelope.Wire(),
	}, progress)
}

func officialURL(endpoint string) (*url.URL, bool) {
	u, err := url.Parse(endpoint)
	if err != nil || u.User != nil || strings.Contains(endpoint, "#") || u.Opaque != "" {
		return nil, false
	}
	if u.Scheme != "https" || (u.Host != OfficialHost && u.Host != OfficialHost+":443") {
		return nil, false
	}
	return u, true
}

func (c Client) send(ctx context.Context, w wire, progress ProgressFunc) (core.Response, error) {
	if w.options.Validate() != nil || strings.TrimSpace(w.Key) == "" || !w.hasMessages || w.Timeout <= 0 ||
		w.MaxResponseBytes < 1 || w.MaxResponseBytes > core.MaxResponseCap {
		return core.Response{}, fail(core.CodeInvalidRequest)
	}
	u, ok := officialURL(w.Endpoint)
	if !ok {
		return core.Response{}, fail(core.CodeInvalidRequest)
	}
	return c.bounded(ctx, u, w, progress)
}

func (c Client) bounded(ctx context.Context, u *url.URL, w wire, progress ProgressFunc) (core.Response, error) {
	if ctx.Err() != nil {
		return core.Response{}, fail(core.CodeCancelled)
	}
	limited, cancel := context.WithTimeout(ctx, w.Timeout)
	defer cancel()
	response, err := c.exchange(limited, u, w, progress)
	switch {
	case ctx.Err() != nil:
		return core.Response{}, fail(core.CodeCancelled)
	case errors.Is(limited.Err(), context.DeadlineExceeded):
		return core.Response{}, fail(core.CodeTimeout)
	case err != nil:
		return core.Response{}, err
	}
	return response, nil
}

func (c Client) exchange(ctx context.Context, u *url.URL, w wire, progress ProgressFunc) (core.Response, error) {
	var none core.Response
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, u.String(), bytes.NewReader(w.body))
	if err != nil {
		return none, fail(core.CodeInvalidRequest)
	}
	req.Header.Set("x-api-key", w.Key)
	req.Header.Set("anthropic-version", "2023-06-01")
	if w.beta != "" {
		req.Header.Set("anthropic-beta", w.beta)
	}
	req.Header.Set("content-type", "application/json")
	res, err := c.HTTP.RoundTrip(req)
	if err != nil {
		return none, fail(core.CodeTransportUnknown)
	}
	defer res.Body.Close()
	var failedBody []byte
	if w.failedUsage != nil && (res.StatusCode < 200 || res.StatusCode >= 300) {
		failedBody, _ = io.ReadAll(io.LimitReader(res.Body, errorBodyCap))
		*w.failedUsage = usageOf(failedBody)
		res.Body = io.NopCloser(bytes.NewReader(failedBody))
	}
	if res.StatusCode == http.StatusTooManyRequests {
		out := fail(core.CodeRateLimited)
		if secs, err := strconv.ParseUint(strings.TrimPrefix(res.Header.Get("retry-after"), "+"), 10, 64); err == nil {
			out.RetryAfterSecs = &secs
		}
		return none, out
	}
	if res.StatusCode < 200 || res.StatusCode >= 300 {
		return none, httpError(res, w.Key)
	}
	if strings.HasPrefix(strings.ToLower(strings.TrimLeft(res.Header.Get("content-type"), " \t")), "text/event-stream") {
		return c.readStream(res.Body, w, progress)
	}
	data, err := io.ReadAll(io.LimitReader(res.Body, int64(w.MaxResponseBytes)+1))
	if len(data) > w.MaxResponseBytes {
		return none, fail(core.CodeTooLarge)
	}
	if err != nil {
		return none, fail(core.CodeTransportUnknown)
	}
	var parsed core.Response
	opts := serdejson.UnmarshalOptions{DefaultMissingFields: w.lenient}
	if serdejson.UnmarshalWithOptions(data, &parsed, opts) != nil {
		return none, fail(core.CodeInvalidResponse)
	}
	return parsed, nil
}

func (c Client) readStream(body io.Reader, w wire, progress ProgressFunc) (core.Response, error) {
	var none core.Response
	assembler := NewStreamAssembler()
	total := 0
	lastReport := c.Clock.MonoNow()
	chunk := make([]byte, 32*1024)
	for {
		n, err := body.Read(chunk)
		if n > 0 {
			total += n
			if total > w.MaxResponseBytes {
				return none, fail(core.CodeTooLarge)
			}
			if err := assembler.Feed(chunk[:n]); err != nil {
				return none, streamFailure(err, w.Key)
			}
			if progress != nil && c.Clock.Since(lastReport) >= core.ProgressInterval {
				lastReport = c.Clock.MonoNow()
				progress(assembler.Progress())
			}
		}
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return none, fail(core.CodeTransportUnknown)
		}
	}
	parsed, err := assembler.Finish()
	if err != nil {
		return none, streamFailure(err, w.Key)
	}
	return parsed, nil
}

func scrub(text, key string) string {
	return strings.ReplaceAll(text, strings.TrimSpace(key), judge.Redacted)
}

func safeMessage(message, key string) *string {
	runes := []rune(scrub(judge.Mask(message), key))
	if len(runes) > errorMessageCap {
		runes = runes[:errorMessageCap]
	}
	return nonEmpty(string(runes))
}

func nonEmpty(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

func streamFailure(err error, key string) *core.APIError {
	var stream *StreamError
	if !errors.As(err, &stream) || !stream.API {
		return fail(core.CodeInvalidResponse)
	}
	out := fail(core.CodeStreamAborted)
	out.Kind = nonEmpty(scrub(strings.TrimSpace(stream.Kind), key))
	out.Message = safeMessage(stream.Message, key)
	slog.Warn("api bot stream error event", "error", out.Error())
	return out
}

func httpError(res *http.Response, key string) *core.APIError {
	out := &core.APIError{Code: core.CodeHTTP, Status: uint16(res.StatusCode)}
	if id := res.Header.Get("request-id"); visibleASCII(id) {
		out.RequestID = nonEmpty(scrub(strings.TrimSpace(id), key))
	}
	data, _ := io.ReadAll(io.LimitReader(res.Body, errorBodyCap))
	var parsed any
	if serdejson.Unmarshal(data, &parsed) == nil {
		top, _ := objectOf(parsed)
		detail, _ := objectOf(top["error"])
		if kind, ok := stringOf(detail, "type"); ok {
			out.Kind = nonEmpty(scrub(strings.TrimSpace(kind), key))
		}
		if message, ok := stringOf(detail, "message"); ok {
			out.Message = safeMessage(message, key)
			if strings.Contains(strings.ToLower(message), "credit balance is too low") {
				kind := "credit_balance_too_low"
				out.Kind = &kind
			}
		}
	}
	slog.Warn("api bot http error response", "error", fmt.Sprint(out))
	return out
}

func usageOf(data []byte) any {
	var parsed any
	if serdejson.Unmarshal(data, &parsed) != nil {
		return nil
	}
	top, _ := objectOf(parsed)
	usage, ok := objectOf(top["usage"])
	if !ok {
		return nil
	}
	return usage
}

func visibleASCII(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] != '\t' && (s[i] < 0x20 || s[i] >= 0x7f) {
			return false
		}
	}
	return true
}
