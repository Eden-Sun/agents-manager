package claudeapi

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/apibot/core"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/serdejson"
)

const (
	streamTotal           = 10 * time.Minute
	unknownModelMaxTokens = 64_000
)

var modelMaxTokens = []struct {
	id     string
	tokens uint32
}{
	{"claude-opus-5-6", 128_000}, {"claude-sonnet-5-6", 128_000},
	{"claude-fable-5-1", 128_000}, {"claude-fable-5", 128_000}, {"claude-opus-5-5", 128_000},
	{"claude-opus-5", 128_000}, {"claude-sonnet-5-5", 128_000},
	{"claude-sonnet-5", 128_000}, {"claude-haiku-5-5", 128_000},
	{"claude-opus-4-8", 128_000}, {"claude-opus-4-7", 128_000},
	{"claude-opus-4-6", 128_000}, {"claude-sonnet-4-6", 128_000},
	{"claude-sonnet-4-5", 64_000}, {"claude-sonnet-4-0", 64_000},
	{"claude-sonnet-4", 64_000}, {"claude-haiku-4-5", 64_000},
	{"claude-opus-4-5", 64_000}, {"claude-3-7-sonnet", 64_000},
	{"claude-opus-4-1", 32_000}, {"claude-opus-4-0", 32_000}, {"claude-opus-4", 32_000},
	{"claude-3-5-sonnet", 8192}, {"claude-3-5-haiku", 8192},
	{"claude-3-opus", 4096}, {"claude-3-sonnet", 4096}, {"claude-3-haiku", 4096},
}

func ModelOutputTokens(model string) uint32 {
	for _, m := range modelMaxTokens {
		suffix, ok := strings.CutPrefix(model, m.id)
		if !ok {
			continue
		}
		date, dated := strings.CutPrefix(suffix, "-")
		if suffix == "" || suffix == "-latest" || dated && len(date) == 8 && strings.Trim(date, "0123456789") == "" {
			return m.tokens
		}
	}
	return unknownModelMaxTokens
}

type StreamingClient struct {
	HTTP ports.APIHTTPPort
}

type streamEvents struct {
	pending []byte
	text    strings.Builder
	out     Outcome
	done    bool
}

func (e *streamEvents) failed() *Error { return statusError(http.StatusBadGateway) }

func (e *streamEvents) tooLarge() *Error {
	return &Error{Kind: KindBadResponse, Detail: "response is too large"}
}

func member(v any, key string) any {
	m, _ := v.(map[string]any)
	return m[key]
}

func (e *streamEvents) feed(chunk []byte) *Error {
	e.pending = append(e.pending, chunk...)
	for {
		end := bytes.IndexByte(e.pending, '\n')
		if end < 0 {
			if len(e.pending) > core.MaxResponseCap {
				return e.tooLarge()
			}
			return nil
		}
		line := e.pending[:end]
		e.pending = e.pending[end+1:]
		if !utf8.Valid(line) {
			return e.failed()
		}
		data, ok := strings.CutPrefix(string(line), "data:")
		if !ok {
			continue
		}
		raw := strings.TrimFunc(data, unicode.IsSpace)
		parsed, err := serdejson.DecodeAny(raw)
		if err != nil {
			return e.failed()
		}
		event, ok := parsed.(map[string]any)
		if !ok {
			continue
		}
		if err := e.apply(event); err != nil {
			return err
		}
	}
}

func (e *streamEvents) apply(event map[string]any) *Error {
	switch event["type"] {
	case "message_start":
		e.out.Model, _ = member(event["message"], "model").(string)
		e.out.Usage = ParseUsage(member(event["message"], "usage"))
		if e.out.Usage != nil {
			e.out.Usage.OutputTokens = nil
		}
	case "content_block_delta":
		if member(event["delta"], "type") != "text_delta" {
			return nil
		}
		text, ok := member(event["delta"], "text").(string)
		if !ok {
			return e.failed()
		}
		if e.text.Len()+len(text) > core.MaxResponseCap {
			return e.tooLarge()
		}
		e.text.WriteString(text)
	case "message_delta":
		if stop, ok := member(event["delta"], "stop_reason").(string); ok {
			e.out.StopReason = stop
		}
		e.addUsage(ParseUsage(event["usage"]))
	case "message_stop":
		e.done = true
	case "error":
		return e.failed()
	}
	return nil
}

func (e *streamEvents) addUsage(delta *Usage) {
	if delta == nil {
		return
	}
	if e.out.Usage == nil {
		e.out.Usage = delta
		return
	}
	u := e.out.Usage
	for _, f := range []struct{ dst, src **int64 }{
		{&u.InputTokens, &delta.InputTokens}, {&u.OutputTokens, &delta.OutputTokens},
		{&u.CacheCreationInputTokens, &delta.CacheCreationInputTokens}, {&u.CacheReadInputTokens, &delta.CacheReadInputTokens},
	} {
		if *f.src != nil {
			*f.dst = *f.src
		}
	}
}

func (c StreamingClient) Send(ctx context.Context, r Request) (Outcome, *Usage, *Error) {
	r.Stream = true
	if e := anthropicEndpoint(r.Endpoint); e != nil {
		return Outcome{}, nil, e
	}
	body, err := r.Body()
	if err != nil {
		return Outcome{}, nil, statusError(0)
	}
	total, stop := context.WithTimeout(ctx, streamTotal)
	defer stop()
	call, cancel := context.WithCancel(total)
	defer cancel()
	idle := max(r.Timeout, time.Millisecond)
	watch := time.AfterFunc(idle, cancel)
	defer watch.Stop()
	header := http.Header{}
	header.Set("X-Api-Key", r.Key)
	header.Set("Anthropic-Version", "2023-06-01")
	res, err := post(call, c.HTTP, r.Endpoint, body, header)
	if err != nil {
		return Outcome{}, nil, transportError(ctx, call, err)
	}
	defer res.Body.Close()
	switch {
	case res.StatusCode == http.StatusTooManyRequests:
		return Outcome{}, nil, rateLimited(res.Header.Get("Retry-After"))
	case res.StatusCode < 200 || res.StatusCode > 299:
		if res.StatusCode == http.StatusBadRequest {
			raw, _ := io.ReadAll(io.LimitReader(res.Body, 8192))
			if anthropicCreditTooLow(raw) {
				return Outcome{}, nil, &Error{Kind: KindNoCredits, Status: uint16(res.StatusCode)}
			}
		}
		return Outcome{}, nil, statusError(res.StatusCode)
	}
	events, chunk := &streamEvents{}, make([]byte, openAIChunkBytes)
	for !events.done {
		n, readErr := res.Body.Read(chunk)
		if n > 0 {
			watch.Reset(idle)
			if err := events.feed(chunk[:n]); err != nil {
				return Outcome{}, events.out.Usage, err
			}
		}
		if errors.Is(readErr, io.EOF) {
			break
		}
		if readErr != nil && !events.done {
			failed := transportError(ctx, call, readErr)
			if failed.Kind == KindNetwork {
				failed = events.failed()
			}
			return Outcome{}, events.out.Usage, failed
		}
	}
	if !events.done {
		return Outcome{}, events.out.Usage, events.failed()
	}
	events.out.Text = events.text.String()
	return events.out, nil, nil
}
