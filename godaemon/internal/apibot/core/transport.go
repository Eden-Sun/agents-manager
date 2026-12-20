package core

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"runtime"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

const (
	TailChars        = 2000
	ProgressInterval = time.Second
	MaxResponseCap   = 8 * 1024 * 1024
)

type StreamProgress struct {
	TextTail            string
	GeneratedChars      int
	OtherBytes          int
	InputTokens         uint64
	OutputTokens        uint64
	CacheReadTokens     uint64
	CacheCreationTokens uint64
	Speed               *string
}

func PushTail(tail, add string) string {
	tail += add
	for n := utf8.RuneCountInString(tail); n > TailChars; n-- {
		_, size := utf8.DecodeRuneInString(tail)
		tail = tail[size:]
	}
	return tail
}

type ErrorCode int

const (
	CodeInvalidRequest ErrorCode = iota + 1
	CodeCancelled
	CodeTimeout
	CodeTransportUnknown
	CodeRateLimited
	CodeHTTP
	CodeStreamAborted
	CodeTooLarge
	CodeInvalidResponse
	CodeInvalidResponseDetail
)

var errorCodeNames = map[ErrorCode]string{
	CodeInvalidRequest:        "InvalidRequest",
	CodeCancelled:             "Cancelled",
	CodeTimeout:               "Timeout",
	CodeTransportUnknown:      "TransportUnknown",
	CodeRateLimited:           "RateLimited",
	CodeHTTP:                  "Http",
	CodeStreamAborted:         "StreamAborted",
	CodeTooLarge:              "TooLarge",
	CodeInvalidResponse:       "InvalidResponse",
	CodeInvalidResponseDetail: "InvalidResponseDetail",
}

type APIError struct {
	Code           ErrorCode
	RetryAfterSecs *uint64
	Status         uint16
	Kind           *string
	Message        *string
	RequestID      *string
	Detail         string
}

func (e APIError) Error() string {
	switch e.Code {
	case CodeHTTP:
		return fmt.Sprintf("Http { status: %d, kind: %s, message: %s, request_id: %s }", e.Status, optLabel(e.Kind), optLen(e.Message), optLabel(e.RequestID))
	case CodeStreamAborted:
		return fmt.Sprintf("StreamAborted { kind: %s, message: %s }", optLabel(e.Kind), optLen(e.Message))
	case CodeRateLimited:
		if e.RetryAfterSecs != nil {
			return fmt.Sprintf("RateLimited { retry_after_secs: Some(%d) }", *e.RetryAfterSecs)
		}
		return "RateLimited { retry_after_secs: None }"
	case CodeInvalidResponseDetail:
		return fmt.Sprintf("InvalidResponseDetail(<len=%d>)", len(e.Detail))
	case CodeInvalidRequest, CodeCancelled, CodeTimeout, CodeTransportUnknown, CodeTooLarge, CodeInvalidResponse:
		return errorCodeNames[e.Code]
	default:
		return errorCodeNames[e.Code]
	}
}

func optLabel(s *string) string {
	if s == nil {
		return "None"
	}
	return "Some(" + SafeLabel(*s) + ")"
}

func optLen(s *string) string {
	if s == nil {
		return "None"
	}
	return fmt.Sprintf("Some(<len=%d>)", len(*s))
}

func (e APIError) GoString() string { return "core.APIError(" + e.Error() + ")" }

type liveHTTP struct{ *http.Transport }

func (liveHTTP) PortMode() ports.Mode { return ports.ModeLive }

func NewLiveHTTP() ports.APIHTTPPort {
	tr := http.DefaultTransport.(*http.Transport).Clone()
	tr.Proxy = http.ProxyFromEnvironment
	tr.DisableCompression = true
	tr.ForceAttemptHTTP2 = true
	return liveHTTP{tr}
}

var monoOrigin = time.Now()
var lastMono atomic.Int64

func monoElapsed() time.Duration {
	elapsed := time.Since(monoOrigin)
	if runtime.GOOS != "windows" {
		return elapsed
	}
	for {
		prev := lastMono.Load()
		next := max(prev+1, int64(elapsed))
		if lastMono.CompareAndSwap(prev, next) {
			return time.Duration(next)
		}
	}
}

type liveTimer struct{ t *time.Timer }

func (t liveTimer) C() <-chan time.Time        { return t.t.C }
func (t liveTimer) Stop() bool                 { return t.t.Stop() }
func (t liveTimer) Reset(d time.Duration) bool { return t.t.Reset(d) }

type liveClock struct{}

func (liveClock) PortMode() ports.Mode        { return ports.ModeLive }
func (liveClock) Now() time.Time              { return time.Now() }
func (liveClock) NowUnixMS() ports.UnixMillis { return time.Now().UnixMilli() }
func (liveClock) MonoNow() ports.MonoTime     { return ports.MonoTime(monoElapsed()) }
func (liveClock) Since(t ports.MonoTime) time.Duration {
	return monoElapsed() - time.Duration(t)
}
func (liveClock) Sleep(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return ctx.Err()
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}
func (liveClock) After(d time.Duration) <-chan time.Time { return time.After(d) }
func (liveClock) NewTimer(d time.Duration) ports.Timer   { return liveTimer{t: time.NewTimer(d)} }

func NewLiveClock() ports.Clock { return liveClock{} }

func (e APIError) LogValue() slog.Value { return slog.StringValue(e.Error()) }
