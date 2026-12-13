package voice

import (
	"context"
	"database/sql"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/serdejson"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/services/ai/creditwatch"
)

const quotaBody = `{"error":{"code":"credit_balance_exhausted","type":"insufficient_quota","message":"You have no credits remaining."}}`
const geminiOKBody = `{"candidates":[{"content":{"parts":[{"text":"你好世界"}]}}]}`

type fallbackCounter struct {
	openai atomic.Int32
	gemini atomic.Int32
	body   atomic.Value
}

func fallbackService(t *testing.T, settings Settings, openaiResolverErr error, port ports.APIHTTPPort) (*Service, *sql.DB) {
	t.Helper()
	s, rw := newService(t, port)
	s.Settings = func(context.Context) Settings { return settings }
	if openaiResolverErr != nil {
		s.Endpoint = func(context.Context) (string, string, error) { return "", "", openaiResolverErr }
	}
	s.GeminiEndpoint = func(context.Context) (string, string, error) {
		return "http://127.0.0.1:9/v1beta/models/gemini-4-hydrogen:generateContent", "k-gemini", nil
	}
	return s, rw
}

func routingPort(c *fallbackCounter, openaiFn, geminiFn func(*http.Request) (*http.Response, error)) roundTrip {
	return func(r *http.Request) (*http.Response, error) {
		if strings.Contains(r.URL.Path, "generateContent") {
			c.gemini.Add(1)
			raw, _ := io.ReadAll(r.Body)
			c.body.Store(raw)
			return geminiFn(r)
		}
		c.openai.Add(1)
		return openaiFn(r)
	}
}

func okOpenAI(text string) func(*http.Request) (*http.Response, error) {
	return func(*http.Request) (*http.Response, error) { return reply(200, `{"text":"`+text+`"}`), nil }
}

func okGemini(*http.Request) (*http.Response, error) { return reply(200, geminiOKBody), nil }

func TestFallbackTriggersReachGemini(t *testing.T) {
	cases := []struct {
		name string
		open func(*http.Request) (*http.Response, error)
	}{
		{"no credits", func(*http.Request) (*http.Response, error) { return reply(429, quotaBody), nil }},
		{"rate limited", func(*http.Request) (*http.Response, error) { return reply(429, `{"error":{"type":"requests"}}`), nil }},
		{"server error", func(*http.Request) (*http.Response, error) { return reply(503, `{}`), nil }},
		{"connection failure", func(*http.Request) (*http.Response, error) { return nil, errors.New("dial tcp: connection refused") }},
		{"timeout", func(*http.Request) (*http.Response, error) {
			return nil, fmt.Errorf("post: %w", context.DeadlineExceeded)
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c := &fallbackCounter{}
			st := Settings{Enabled: true, Provider: ProviderOpenAI, Backup: true}
			s, _ := fallbackService(t, st, nil, routingPort(c, tc.open, okGemini))
			r := transcribe(s, testID, fixture(t, "short.ogg"))
			if r.Err != nil || r.Transcript.Text != "你好世界" {
				t.Fatalf("result=%+v err=%v", r.Transcript, r.Err)
			}
			if c.openai.Load() != 1 || c.gemini.Load() != 1 {
				t.Fatalf("calls openai=%d gemini=%d", c.openai.Load(), c.gemini.Load())
			}
		})
	}
}

func TestFallbackOnMissingKey(t *testing.T) {
	c := &fallbackCounter{}
	st := Settings{Enabled: true, Provider: ProviderOpenAI, Backup: true}
	s, _ := fallbackService(t, st, ErrKey, routingPort(c, okOpenAI("unused"), okGemini))
	r := transcribe(s, testID, fixture(t, "short.ogg"))
	if r.Err != nil || r.Transcript.Text != "你好世界" {
		t.Fatalf("result=%+v err=%v", r.Transcript, r.Err)
	}
	if c.openai.Load() != 0 || c.gemini.Load() != 1 {
		t.Fatalf("calls openai=%d gemini=%d", c.openai.Load(), c.gemini.Load())
	}
}

func TestNoFallbackOnBadAudioOrOther4xx(t *testing.T) {
	cases := []struct {
		name   string
		open   func(*http.Request) (*http.Response, error)
		reason string
	}{
		{"bad audio", func(*http.Request) (*http.Response, error) {
			return reply(400, `{"error":{"code":"invalid_audio"}}`), nil
		}, "transcription_upstream_error"},
		{"unauthorized", func(*http.Request) (*http.Response, error) { return reply(401, `{}`), nil }, "transcription_upstream_error"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c := &fallbackCounter{}
			st := Settings{Enabled: true, Provider: ProviderOpenAI, Backup: true}
			s, _ := fallbackService(t, st, nil, routingPort(c, tc.open, okGemini))
			r := transcribe(s, testID, fixture(t, "short.ogg"))
			if reason(r) != tc.reason {
				t.Fatalf("reason=%q err=%v", reason(r), r.Err)
			}
			if c.gemini.Load() != 0 {
				t.Fatalf("gemini must not be called, calls=%d", c.gemini.Load())
			}
		})
	}
}

func TestBothProvidersFailNamesBothReasons(t *testing.T) {
	c := &fallbackCounter{}
	open := func(*http.Request) (*http.Response, error) { return reply(503, `{}`), nil }
	gem := func(*http.Request) (*http.Response, error) { return reply(500, `{}`), nil }
	st := Settings{Enabled: true, Provider: ProviderOpenAI, Backup: true}
	s, _ := fallbackService(t, st, nil, routingPort(c, open, gem))
	r := transcribe(s, testID, fixture(t, "short.ogg"))
	var e Error
	if !errors.As(r.Err, &e) || e.Code != ErrAllProvidersFailedCode {
		t.Fatalf("err=%v", r.Err)
	}
	if !strings.Contains(e.Detail, "transcription_upstream_error") || e.Status != http.StatusBadGateway {
		t.Fatalf("detail=%q status=%d", e.Detail, e.Status)
	}
	body := e.Body()
	if body["detail"] != e.Detail || body["reason"] != ErrAllProvidersFailedCode {
		t.Fatalf("body=%v", body)
	}
}

func TestPrimaryGeminiWithOpenAIBackup(t *testing.T) {
	c := &fallbackCounter{}
	gem := func(*http.Request) (*http.Response, error) { return reply(503, `{}`), nil }
	st := Settings{Enabled: true, Provider: ProviderGemini, Backup: true}
	s, _ := fallbackService(t, st, nil, routingPort(c, okOpenAI("來自備援"), gem))
	r := transcribe(s, testID, fixture(t, "short.ogg"))
	if r.Err != nil || r.Transcript.Text != "來自備援" {
		t.Fatalf("result=%+v err=%v", r.Transcript, r.Err)
	}
	if c.gemini.Load() != 1 || c.openai.Load() != 1 {
		t.Fatalf("calls gemini=%d openai=%d", c.gemini.Load(), c.openai.Load())
	}
}

func TestPrimaryGeminiSuccessSkipsOpenAI(t *testing.T) {
	c := &fallbackCounter{}
	st := Settings{Enabled: true, Provider: ProviderGemini, Backup: true}
	s, _ := fallbackService(t, st, nil, routingPort(c, okOpenAI("unused"), okGemini))
	r := transcribe(s, testID, fixture(t, "short.ogg"))
	if r.Err != nil || r.Transcript.Text != "你好世界" {
		t.Fatalf("result=%+v err=%v", r.Transcript, r.Err)
	}
	if c.openai.Load() != 0 {
		t.Fatalf("openai must not be called, calls=%d", c.openai.Load())
	}
}

func TestBackupDisabledNeverCallsGemini(t *testing.T) {
	c := &fallbackCounter{}
	open := func(*http.Request) (*http.Response, error) { return reply(503, `{}`), nil }
	st := Settings{Enabled: true, Provider: ProviderOpenAI, Backup: false}
	s, _ := fallbackService(t, st, nil, routingPort(c, open, okGemini))
	r := transcribe(s, testID, fixture(t, "short.ogg"))
	if reason(r) != "transcription_upstream_error" {
		t.Fatalf("reason=%q err=%v", reason(r), r.Err)
	}
	if c.gemini.Load() != 0 {
		t.Fatalf("gemini must not be called, calls=%d", c.gemini.Load())
	}
}

func TestGeminiNoCreditsIsNamedNoCredits(t *testing.T) {
	creditwatch.Clear(creditwatch.ProviderGemini)
	defer creditwatch.Clear(creditwatch.ProviderGemini)
	c := &fallbackCounter{}
	gem := func(*http.Request) (*http.Response, error) {
		return reply(429, `{"error":{"status":"RESOURCE_EXHAUSTED","message":"quota exceeded"}}`), nil
	}
	st := Settings{Enabled: true, Provider: ProviderOpenAI, Backup: true}
	s, _ := fallbackService(t, st, ErrKey, routingPort(c, okOpenAI("unused"), gem))
	r := transcribe(s, testID, fixture(t, "short.ogg"))
	var e Error
	if !errors.As(r.Err, &e) || e.Code != ErrAllProvidersFailedCode || !strings.Contains(e.Detail, "transcription_no_credits") {
		t.Fatalf("err=%v", r.Err)
	}
	if creditwatch.Since(creditwatch.ProviderGemini) == nil {
		t.Fatal("gemini exhaustion must be recorded")
	}
}

func TestMp4ToGeminiIsExplicitlyUnsupported(t *testing.T) {
	c := &fallbackCounter{}
	st := Settings{Enabled: true, Provider: ProviderOpenAI, Backup: true}
	s, _ := fallbackService(t, st, ErrKey, routingPort(c, okOpenAI("unused"), okGemini))
	r := transcribe(s, testID, fixture(t, "fragmented.mp4"))
	var e Error
	if !errors.As(r.Err, &e) || !strings.Contains(e.Detail, "unsupported_audio_format") {
		t.Fatalf("err=%v", r.Err)
	}
	if c.gemini.Load() != 0 {
		t.Fatalf("gemini must not receive mp4, calls=%d", c.gemini.Load())
	}
	c2 := &fallbackCounter{}
	st2 := Settings{Enabled: true, Provider: ProviderGemini, Backup: true}
	s2, _ := fallbackService(t, st2, nil, routingPort(c2, okOpenAI("來自備援"), okGemini))
	r2 := transcribe(s2, nextID, fixture(t, "fragmented.mp4"))
	if r2.Err != nil || r2.Transcript.Text != "來自備援" {
		t.Fatalf("result=%+v err=%v, want mp4 skipped at gemini and transcribed by openai backup", r2.Transcript, r2.Err)
	}
	if c2.gemini.Load() != 0 || c2.openai.Load() != 1 {
		t.Fatalf("calls gemini=%d openai=%d, want 0/1", c2.gemini.Load(), c2.openai.Load())
	}
}

func TestWebmRemuxedToOggForGemini(t *testing.T) {
	ogg, err := remuxWebmToOgg(fixture(t, "short.webm"))
	if err != nil {
		t.Fatal(err)
	}
	format, err := ValidateAudio(ogg)
	if err != nil || format != FormatOgg {
		t.Fatalf("remuxed validate format=%v err=%v", format, err)
	}
	c := &fallbackCounter{}
	open := func(*http.Request) (*http.Response, error) { return reply(503, `{}`), nil }
	st := Settings{Enabled: true, Provider: ProviderOpenAI, Backup: true}
	s, _ := fallbackService(t, st, nil, routingPort(c, open, okGemini))
	r := transcribe(s, testID, fixture(t, "short.webm"))
	if r.Err != nil || r.Transcript.Text != "你好世界" {
		t.Fatalf("result=%+v err=%v", r.Transcript, r.Err)
	}
	raw, ok := c.body.Load().([]byte)
	if !ok {
		t.Fatal("gemini body not captured")
	}
	var payload struct {
		Contents []struct {
			Parts []struct {
				InlineData *struct {
					MimeType string `json:"mimeType"`
					Data     string `json:"data"`
				} `json:"inlineData"`
			} `json:"parts"`
		} `json:"contents"`
	}
	if err := serdejson.Unmarshal(raw, &payload); err != nil || len(payload.Contents) != 1 || len(payload.Contents[0].Parts) != 2 {
		t.Fatalf("payload err=%v parts=%v", err, payload.Contents)
	}
	inline := payload.Contents[0].Parts[1].InlineData
	if inline == nil || inline.MimeType != "audio/ogg" {
		t.Fatalf("inline=%+v", inline)
	}
	decoded, err := base64.StdEncoding.DecodeString(inline.Data)
	if err != nil {
		t.Fatal(err)
	}
	if f, err := ValidateAudio(decoded); err != nil || f != FormatOgg {
		t.Fatalf("sent audio validate format=%v err=%v", f, err)
	}
}

func TestFallbackSharesOneAdmissionRow(t *testing.T) {
	c := &fallbackCounter{}
	open := func(*http.Request) (*http.Response, error) { return reply(503, `{}`), nil }
	st := Settings{Enabled: true, Provider: ProviderOpenAI, Backup: true}
	s, rw := fallbackService(t, st, nil, routingPort(c, open, okGemini))
	r := transcribe(s, testID, fixture(t, "short.ogg"))
	if r.Err != nil {
		t.Fatalf("err=%v", r.Err)
	}
	if n := rows(t, rw); n != 1 {
		t.Fatalf("admission rows=%d, want 1", n)
	}
}
