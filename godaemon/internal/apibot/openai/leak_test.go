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

func sendCapturingLogs(t *testing.T, key string, status int, hdr http.Header, body []byte) (string, string, core.Response, bool) {
	t.Helper()
	var sink syncLogBuffer
	prev := slog.Default()
	logger := slog.New(slog.NewTextHandler(&sink, &slog.HandlerOptions{Level: slog.LevelDebug}))
	slog.SetDefault(logger)
	defer slog.SetDefault(prev)

	httpClient := newFakeHTTP()
	httpClient.enqueueBytes(status, hdr, body)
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
		Endpoint:         OfficialEndpoint,
		Key:              key,
		Timeout:          5 * time.Second,
		MaxResponseBytes: 1024 * 1024,
	}
	resp, sendErr := provider.Send(context.Background(), transport, req, nil)
	shown := "ok"
	if sendErr != nil {
		shown = fmt.Sprintf("%+v | %#v | %s", sendErr, sendErr, sendErr.Error())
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
	shown, logs, _, ok := sendCapturingLogs(t, leakSentinelKey, 401, http.Header{"Content-Type": []string{"application/json"}}, body)
	if ok {
		t.Fatal("expected 401 to fail")
	}
	if strings.Contains(shown, leakSentinelKey) {
		t.Fatalf("error text leaked key: %s", shown)
	}
	if strings.Contains(logs, leakSentinelKey) {
		t.Fatalf("logs leaked key: %s", logs)
	}
	if !strings.Contains(shown, "message: Some(<len=") {
		t.Fatalf("expected the upstream message to be reported by length only: %s", shown)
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
	shown, logs, resp, ok := sendCapturingLogs(t, leakSentinelKey, 200, http.Header{"Content-Type": []string{"text/event-stream"}}, stream)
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
	shown, logs, _, ok := sendCapturingLogs(t, leakSentinelKey, 200, http.Header{"Content-Type": []string{"text/event-stream"}}, stream)
	if ok {
		t.Fatal("expected stream error to fail")
	}
	if strings.Contains(shown, leakSentinelKey) || strings.Contains(logs, leakSentinelKey) {
		t.Fatalf("leaked key: shown=%s\nlogs=%s", shown, logs)
	}
}

func TestHTTPErrorEchoingKeyInCodeAndRequestIDNeverLeaksIntoLogOrError(t *testing.T) {
	body, err := serdejson.Marshal(map[string]any{
		"error": map[string]any{
			"code":    "err_" + leakSentinelKey,
			"type":    "invalid_request_error",
			"message": "bad request for " + leakSentinelKey,
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	hdr := http.Header{
		"Content-Type": []string{"application/json"},
		"X-Request-Id": []string{"req-" + leakSentinelKey},
	}
	shown, logs, _, ok := sendCapturingLogs(t, leakSentinelKey, 400, hdr, body)
	if ok {
		t.Fatal("expected 400 to fail")
	}
	if strings.Contains(shown, leakSentinelKey) {
		t.Fatalf("error leaked key: %s", shown)
	}
	if strings.Contains(logs, leakSentinelKey) {
		t.Fatalf("logs leaked key from error.code or X-Request-Id: %s", logs)
	}
	if !strings.Contains(logs, "redacted") {
		t.Fatalf("expected scrubbed warning log with redacted marker, got: %s", logs)
	}
}

func TestHTTPErrorMessageEchoingThePromptNeverReachesLogs(t *testing.T) {
	const promptEcho = "SECRET-PROMPT-ECHO-930"
	body, err := serdejson.Marshal(map[string]any{
		"error": map[string]any{
			"type":    "invalid_request_error",
			"message": "rejected input: " + promptEcho,
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	_, logs, _, ok := sendCapturingLogs(t, leakSentinelKey, 400, http.Header{"Content-Type": []string{"application/json"}}, body)
	if ok {
		t.Fatal("expected 400 to fail")
	}
	if strings.Contains(logs, promptEcho) || strings.Contains(logs, leakSentinelKey) {
		t.Fatalf("logs carried upstream message text or the key: %s", logs)
	}
	if !strings.Contains(logs, "openai api http error response") {
		t.Fatalf("expected the scrubbed status warning, got: %s", logs)
	}
}

func TestOpenAITypesNeverLeakUserTextOrSecretsInFmtOrJSONLogs(t *testing.T) {
	const (
		userSecret   = "SECRET-USER-PROMPT-TEXT-901"
		sysSecret    = "SECRET-SYSTEM-INSTRUCTIONS-902"
		toolArgVal   = "SECRET-TOOL-COMMAND-903"
		toolOutVal   = "SECRET-TOOL-OUTPUT-904"
		callIDSecret = "SECRET-CALL-ID-905"
		sseSecret    = "SECRET-SSE-DATA-906"
		deltaSecret  = "SECRET-TEXT-DELTA-907"
		failMsg      = "SECRET-OUTCOME-FAIL-MSG-908"
		outText      = "SECRET-MODEL-OUTPUT-TEXT-909"
		respID       = "resp_visible_id_42"
		otherSecret  = "SECRET-INCOMPLETE-OTHER-910"
		classSecret  = "SECRET-ERROR-CLASS-CODE-911"
		toolNameSec  = "SECRET-TOOL-NAME-912"
		endpointSec  = "SECRET-ENDPOINT-QUERY-913"
	)

	ri, err := NewReplayItem(map[string]any{
		"type":              "reasoning",
		"id":                "rs_1",
		"summary":           []any{},
		"encrypted_content": leakSentinelEnc,
	})
	if err != nil {
		t.Fatal(err)
	}
	itemUser := UserInput(userSecret)
	itemReplay := ReplayInput(ri)
	itemToolOut := ToolOutputInput(callIDSecret, toolOutVal)
	effort := "medium"
	req := Request{
		Model:           "gpt-6-luna",
		Instructions:    sysSecret,
		Input:           []InputItem{itemUser, itemReplay, itemToolOut},
		Tools:           []ToolSpec{{Name: "bash", Description: "d"}},
		Effort:          &effort,
		MaxOutputTokens: 1024,
	}
	tc := ToolCall{
		CallID:    callIDSecret,
		Name:      toolNameSec,
		Arguments: map[string]any{"command": toolArgVal},
	}
	evName := "response.output_text.delta"
	ev := SseEvent{Event: &evName, Data: sseSecret}
	updDelta := Update{Kind: UpdateTextDelta, Delta: deltaSecret}
	updAct := Update{Kind: UpdateActivity, Bytes: 42}
	rid := respID
	mo := ModelOutput{
		ResponseID: &rid,
		Text:       outText,
		ToolCalls:  []ToolCall{tc},
		Replay:     []ReplayItem{ri},
		Stop:       StopToolUse,
	}
	outCompleted := Outcome{Kind: OutcomeCompleted, Output: &mo}
	outIncomplete := Outcome{Kind: OutcomeIncomplete, Reason: IncompleteReason{Kind: IncompleteOther, Other: otherSecret}, PartialToolCall: true, Output: &mo}
	outFailed := Outcome{Kind: OutcomeFailed, Code: "server_error", Message: failMsg, Class: ErrorClass{Kind: ErrClassUnknown, Code: classSecret}}
	tr := core.Transport{Endpoint: "https://api.openai.com/v1/responses?key=" + endpointSec, Key: leakSentinelKey, Timeout: time.Second, MaxResponseBytes: 1024}

	var jsonBuf bytes.Buffer
	jlog := slog.New(slog.NewJSONHandler(&jsonBuf, &slog.HandlerOptions{Level: slog.LevelDebug}))
	jlog.Info("audit",
		"user_item", itemUser,
		"user_item_ptr", &itemUser,
		"replay_item", itemReplay,
		"tool_out_item", itemToolOut,
		"req", req,
		"req_ptr", &req,
		"tool_call", tc,
		"tool_call_ptr", &tc,
		"sse_event", ev,
		"sse_event_ptr", &ev,
		"upd_delta", updDelta,
		"upd_delta_ptr", &updDelta,
		"upd_act", updAct,
		"model_output", mo,
		"model_output_ptr", &mo,
		"outcome_completed", outCompleted,
		"outcome_completed_ptr", &outCompleted,
		"outcome_incomplete", outIncomplete,
		"outcome_failed", outFailed,
		"transport", tr,
	)

	formatted := fmt.Sprintf(
		"%+v %#v | %+v %#v | %+v %#v | %+v %#v | %+v %#v | %+v %#v | %+v %#v | %+v %#v | %+v %#v | %+v %#v | %+v %#v | %+v %#v | %+v %#v",
		itemUser, &itemUser,
		itemReplay, &itemReplay,
		itemToolOut, &itemToolOut,
		req, &req,
		tc, &tc,
		ev, &ev,
		updDelta, &updDelta,
		updAct, &updAct,
		mo, &mo,
		outCompleted, &outCompleted,
		outIncomplete, &outIncomplete,
		outFailed, &outFailed,
		tr, &tr,
	)

	for _, surface := range []struct {
		name string
		text string
	}{
		{"fmt", formatted},
		{"slog_json", jsonBuf.String()},
	} {
		for _, secret := range []string{
			userSecret, sysSecret, toolArgVal, toolOutVal, callIDSecret,
			sseSecret, deltaSecret, failMsg, outText, leakSentinelEnc, "encrypted_content",
			otherSecret, classSecret, toolNameSec, endpointSec, leakSentinelKey,
		} {
			if strings.Contains(surface.text, secret) {
				t.Fatalf("%s leaked %q: %s", surface.name, secret, surface.text)
			}
		}
		if !strings.Contains(surface.text, respID) {
			t.Fatalf("%s missing ModelOutput response_id value %q: %s", surface.name, respID, surface.text)
		}
		if strings.Contains(surface.text, "response_id=0x") {
			t.Fatalf("%s printed pointer address for response_id: %s", surface.name, surface.text)
		}
	}
}
