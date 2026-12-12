package claudeapi

import (
	"bytes"
	"context"
	"io"
	"log/slog"
	"strings"
	"testing"
	"time"
)

func TestOpenAIRejectionNamesOpenAIAndLogsOnlyStatusClassAndCodes(t *testing.T) {
	var buf bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, nil)))
	t.Cleanup(func() { slog.SetDefault(prev) })
	body := `{"error":{"message":"PROMPT-ECHO-PROBE","type":"invalid_request_error","code":"model_not_found"}}`
	port := wired(400, nil, 0, io.EOF, body)
	_, _, err := OpenAIClient{HTTP: port}.Send(context.Background(), Request{Endpoint: openAITestEndpoint, Key: "sk-openai-probe-0002", Model: "gpt-6-luna", Prompt: "SECRET-PROMPT", MaxTokens: 100, Timeout: time.Minute})
	if err == nil || err.Kind != KindRejected || err.Error() != "openai api rejected the request (HTTP 400)" {
		t.Fatal(err)
	}
	logs := buf.String()
	if !strings.Contains(logs, "level=WARN") || !strings.Contains(logs, "status=400") || !strings.Contains(logs, "class=rejected") ||
		!strings.Contains(logs, "code=model_not_found") || !strings.Contains(logs, "type=invalid_request_error") ||
		strings.Contains(logs, "sk-openai-probe-0002") || strings.Contains(logs, "SECRET-PROMPT") || strings.Contains(logs, "PROMPT-ECHO-PROBE") {
		t.Fatal(logs)
	}
}

func TestOpenAIErrorCodesAreSanitisedAndCapped(t *testing.T) {
	code, kind := openAIErrorCodes([]byte(`{"error":{"code":"Bad Code/../x","type":"` + strings.Repeat("a", 80) + `"}}`))
	if code != "adode..x" || len(kind) != 64 {
		t.Fatal(code, len(kind))
	}
	if code, kind := openAIErrorCodes([]byte("not json")); code != "" || kind != "" {
		t.Fatal(code, kind)
	}
}
