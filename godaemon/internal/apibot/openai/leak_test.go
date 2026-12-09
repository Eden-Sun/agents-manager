package openai

import (
	"bytes"
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/apibot/core"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports/portstest"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/serdejson"
)

const (
	leakSentinelKey = "sk-test-SENTINEL-XYZ"
	leakSentinelEnc = "ENC-SENTINEL-reasoning-blob-42"
)

type syncLogBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncLogBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncLogBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func sendCapturingLogs(t *testing.T, key string, status int, ctype string, body []byte) (string, string, core.Response, bool) {
	t.Helper()
	var sink syncLogBuffer
	prev := slog.Default()
	logger := slog.New(slog.NewTextHandler(&sink, &slog.HandlerOptions{Level: slog.LevelDebug}))
	slog.SetDefault(logger)
	defer slog.SetDefault(prev)

	httpClient := newFakeHTTP()
	httpClient.enqueueBytes(status, http.Header{"Content-Type": []string{ctype}}, body)
	clock := portstest.NewFakeClock(1700000000000)

	provider, err := WithStandardPricing(core.SessionOptions{
		Model:           "gpt-6-luna",
		Effort:          "medium",
		MaxOutputTokens: 4096,
	}, httpClient.Port, clock)
	if err != nil {
		t.Fatal(err)
	}
	messages := []core.Message{{Role: "user", Content: "hi"}}
	req, err := provider.Encode("medium", "sys", messages, nil)
	if err != nil {
		t.Fatal(err)
	}
	transport := core.Transport{
		Endpoint:         "http://127.0.0.1:9/v1/responses",
		Key:              key,
		Timeout:          5 * time.Second,
		MaxResponseBytes: 1024 * 1024,
	}
	resp, sendErr := provider.Send(context.Background(), transport, req, nil)
	shown := "ok"
	if sendErr != nil {
		shown = fmt.Sprintf("%+v | %#v | %s", sendErr, sendErr, sendErr.Error())
	} else {
		_ = ports.ModeReplay
	}
	return shown, sink.String(), resp, sendErr == nil
}

func TestA401ThatEchoesTheKeyLeaksItIntoNeitherLogNorError(t *testing.T) {
	body, err := serdejson.Marshal(map[string]any{
		"error": map[string]any{
			"code":    "invalid_api_key",
			"type":    "invalid_request_error",
			"message": fmt.Sprintf("Incorrect API key provided: %s.", leakSentinelKey),
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	shown, logs, _, ok := sendCapturingLogs(t, leakSentinelKey, 401, "application/json", body)
	if ok {
		t.Fatal("expected 401 to fail")
	}
	if strings.Contains(shown, leakSentinelKey) {
		t.Fatalf("error text leaked key: %s", shown)
	}
	if strings.Contains(logs, leakSentinelKey) {
		t.Fatalf("logs leaked key: %s", logs)
	}
	if !strings.Contains(shown, "redacted") {
		t.Fatalf("expected redacted marker in error: %s", shown)
	}
}

func TestASuccessfulTurnWithEncryptedReasoningLeaksNeitherKeyNorReasoningIntoLog(t *testing.T) {
	msg := messageItem("好")
	stream := sseEncode([]map[string]any{
		{"type": "response.created", "response": map[string]any{"id": "resp_2"}},
		{"type": "response.output_item.done", "output_index": 0, "item": map[string]any{
			"type": "reasoning", "id": "rs_1", "summary": []any{}, "encrypted_content": leakSentinelEnc,
		}},
		{"type": "response.output_item.done", "output_index": 1, "item": msg},
		{"type": "response.completed", "response": map[string]any{
			"id":     "resp_2",
			"status": "completed",
			"output": []any{
				map[string]any{"type": "reasoning", "id": "rs_1", "summary": []any{}, "encrypted_content": leakSentinelEnc},
				msg,
			},
			"usage": map[string]any{
				"input_tokens":          900,
				"input_tokens_details":  map[string]any{"cached_tokens": 300, "cache_write_tokens": 0},
				"output_tokens":         30,
				"output_tokens_details": map[string]any{"reasoning_tokens": 0},
				"total_tokens":          930,
			},
		}},
	})
	shown, logs, resp, ok := sendCapturingLogs(t, leakSentinelKey, 200, "text/event-stream", stream)
	if !ok {
		t.Fatalf("expected success, got %s", shown)
	}
	if strings.Contains(logs, leakSentinelKey) {
		t.Fatalf("logs leaked key: %s", logs)
	}
	if strings.Contains(logs, leakSentinelEnc) || strings.Contains(logs, "encrypted_content") {
		t.Fatalf("logs leaked encrypted reasoning: %s", logs)
	}
	respDiag := fmt.Sprintf("%s %+v %#v", resp.String(), resp, resp)
	if strings.Contains(respDiag, leakSentinelEnc) || strings.Contains(respDiag, leakSentinelKey) {
		t.Fatalf("response String/GoString leaked secret: %s", respDiag)
	}
}

func TestAStreamThatFailsMidwayAndEchoesTheKeyLeaksItNowhere(t *testing.T) {
	stream := sseEncode([]map[string]any{
		{"type": "response.created", "response": map[string]any{"id": "resp_3"}},
		{"type": "error", "code": "server_error", "message": fmt.Sprintf("upstream failed for %s", leakSentinelKey)},
	})
	shown, logs, _, ok := sendCapturingLogs(t, leakSentinelKey, 200, "text/event-stream", stream)
	if ok {
		t.Fatal("expected stream error to fail")
	}
	if strings.Contains(shown, leakSentinelKey) || strings.Contains(logs, leakSentinelKey) {
		t.Fatalf("leaked key: shown=%s\nlogs=%s", shown, logs)
	}
}
