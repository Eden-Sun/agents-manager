package claudeapi

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/apibot/core"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ctxcut"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

func statusError(status int) *Error {
	switch code := uint16(status); {
	case status == 0:
		return &Error{Kind: KindNetwork}
	case status == http.StatusUnauthorized || status == http.StatusForbidden:
		return &Error{Kind: KindAuth, Status: code}
	case status >= 500:
		return &Error{Kind: KindServer, Status: code}
	default:
		return &Error{Kind: KindRejected, Status: code}
	}
}

func anthropicCreditTooLow(raw []byte) bool {
	return strings.Contains(strings.ToLower(string(raw)), "credit balance is too low")
}

func rateLimited(retryAfter string) *Error {
	secs, err := strconv.ParseUint(strings.TrimPrefix(strings.TrimSpace(retryAfter), "+"), 10, 64)
	if err != nil {
		return &Error{Kind: KindRateLimited}
	}
	return &Error{Kind: KindRateLimited, RetryAfterSecs: &secs}
}

func transportError(parent, call context.Context, err error) *Error {
	var timeout interface{ Timeout() bool }
	switch {
	case ctxcut.Err(parent) != nil:
		return &Error{Kind: KindCancelled}
	case ctxcut.Err(call) != nil, errors.As(err, &timeout) && timeout.Timeout():
		return &Error{Kind: KindTimeout}
	}
	return &Error{Kind: KindNetwork}
}

func anthropicEndpoint(endpoint string) *Error {
	u, err := url.Parse(endpoint)
	if err != nil || !strings.EqualFold(u.Scheme, "https") || u.Host == "" || u.User != nil {
		return &Error{Kind: KindBadConfig, Detail: "[claude_api] endpoint 必須是 https:// 開頭的完整網址，且不能含帳號或密碼；請到設定改成 https 網址（金鑰沒有送出）"}
	}
	return nil
}

func post(ctx context.Context, port ports.APIHTTPPort, endpoint string, body []byte, header http.Header) (*http.Response, error) {
	if port == nil {
		return nil, errors.New("api http port is not wired")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		return nil, errors.New("api endpoint is not a usable url")
	}
	req.Header = header
	req.Header.Set("Content-Type", "application/json")
	return port.RoundTrip(req)
}

func budget(ctx context.Context, d time.Duration) (context.Context, context.CancelFunc) {
	return context.WithTimeout(ctx, max(d, time.Millisecond))
}

func (c Client) Send(ctx context.Context, r Request) (Outcome, *Usage, *Error) {
	if e := anthropicEndpoint(r.Endpoint); e != nil {
		return Outcome{}, nil, e
	}
	body, err := r.Body()
	if err != nil {
		return Outcome{}, nil, &Error{Kind: KindBadConfig, Detail: "request could not be encoded"}
	}
	call, cancel := budget(ctx, r.Timeout)
	defer cancel()
	header := http.Header{}
	header.Set("X-Api-Key", r.Key)
	header.Set("Anthropic-Version", "2023-06-01")
	res, err := post(call, c.API.HTTP, r.Endpoint, body, header)
	if err != nil {
		return Outcome{}, nil, transportError(ctx, call, err)
	}
	defer res.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(res.Body, core.MaxResponseCap+1))
	if err != nil {
		if ctx.Err() != nil {
			return Outcome{}, nil, &Error{Kind: KindCancelled}
		}
		return Outcome{}, nil, statusError(res.StatusCode)
	}
	if len(raw) > core.MaxResponseCap {
		return Outcome{}, nil, &Error{Kind: KindBadResponse, Detail: "response is too large"}
	}
	reply := decodeReply(raw)
	usage := ParseUsage(reply["usage"])
	switch {
	case res.StatusCode == http.StatusTooManyRequests:
		return Outcome{}, usage, rateLimited(res.Header.Get("Retry-After"))
	case res.StatusCode < 200 || res.StatusCode > 299:
		if anthropicCreditTooLow(raw) {
			return Outcome{}, usage, &Error{Kind: KindNoCredits, Status: uint16(res.StatusCode)}
		}
		return Outcome{}, usage, statusError(res.StatusCode)
	}
	content, _ := reply["content"].([]any)
	model, _ := reply["model"].(string)
	stop, _ := reply["stop_reason"].(string)
	return Outcome{Text: messageText(content), Model: model, StopReason: stop, Usage: usage}, nil, nil
}
