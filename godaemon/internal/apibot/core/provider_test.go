package core

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

func TestStateDebugCountsMessagesAndHidesTranscript(t *testing.T) {
	const sentinel, enc = "sk-test-SENTINEL-XYZ-user-text", "ENC-SENTINEL-reasoning-blob-42"
	system, provider := sentinel, "openai"
	s := State{
		Messages:  []Message{{Role: "user", Content: sentinel}},
		Responses: []Response{{ID: "r", Model: "m", Content: []any{map[string]any{"type": "reasoning", "encrypted_content": enc}}, StopReason: "end_turn", Usage: map[string]any{}}},
		System:    &system,
		Provider:  &provider,
	}
	for _, text := range []string{s.String(), fmt.Sprintf("%v %+v %#v", s, &s, s)} {
		if strings.Contains(text, sentinel) || strings.Contains(text, enc) || strings.Contains(text, "encrypted_content") {
			t.Fatalf("leak: %s", text)
		}
		for _, want := range []string{"1 messages", "1 responses", `provider: Some("openai")`} {
			if !strings.Contains(text, want) {
				t.Fatalf("missing %q: %s", want, text)
			}
		}
	}
}

func TestTransportFormattingNeverShowsKey(t *testing.T) {
	tr := Transport{Endpoint: "https://x", Key: "sk-ant-secret"}
	if text := fmt.Sprintf("%v %+v %#v %s", tr, &tr, tr, tr); strings.Contains(text, "sk-ant-secret") {
		t.Fatalf("leak: %s", text)
	}
}

func TestPushTailKeepsLastCharacters(t *testing.T) {
	got := PushTail(strings.Repeat("世", TailChars), "END")
	if utf8.RuneCountInString(got) != TailChars || !strings.HasSuffix(got, "世END") {
		t.Fatalf("tail %d", utf8.RuneCountInString(got))
	}
}

func TestLiveHTTPAndLiveClockDefaults(t *testing.T) {
	port := NewLiveHTTP()
	if port.PortMode() != ports.ModeLive {
		t.Fatalf("unexpected mode: %v", port.PortMode())
	}
	lh, ok := port.(liveHTTP)
	if !ok || !lh.DisableCompression || !lh.ForceAttemptHTTP2 || lh.TLSHandshakeTimeout <= 0 || lh.DialContext == nil {
		t.Fatalf("unexpected liveHTTP transport settings: %+v", port)
	}
	clk := NewLiveClock()
	if clk.PortMode() != ports.ModeLive {
		t.Fatalf("unexpected clock mode: %v", clk.PortMode())
	}
	start := clk.MonoNow()
	if err := clk.Sleep(context.Background(), 2*time.Millisecond); err != nil {
		t.Fatalf("Sleep: %v", err)
	}
	if clk.Since(start) <= 0 {
		t.Fatalf("expected positive Since after sleep, got %v", clk.Since(start))
	}
}
