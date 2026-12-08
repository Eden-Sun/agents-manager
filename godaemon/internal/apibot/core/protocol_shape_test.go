package core

import (
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
)

func TestMessageStringShowsShapeNotContent(t *testing.T) {
	m := Message{Role: "assistant", Content: []any{map[string]any{"type": "text", "text": "secret"}, "x"}}
	want := `Message { role: "assistant", content: <array len=2 types=["text", "?"]> }`
	if got := m.String(); got != want {
		t.Fatalf("got %s\nwant %s", got, want)
	}
	esc := Message{Role: `q"\`, Content: "hi"}
	if got := esc.String(); got != `Message { role: "q\"\\", content: <str len=2> }` {
		t.Fatalf("escape: %s", got)
	}
}

func TestResponseStringRedactsUsage(t *testing.T) {
	r := Response{Model: config.APIBotModel, StopReason: "end_turn", Content: []any{"a"}, Usage: map[string]any{"input_tokens": 1}}
	want := `Response { model: "claude-opus-5-5", stop_reason: "end_turn", content: <len=1>, usage: <redacted> }`
	if got := r.String(); got != want {
		t.Fatalf("got %s", got)
	}
}

func TestToolsAmongValidatesBeforeReturning(t *testing.T) {
	ok := Response{
		ID: "msg_1", Model: config.APIBotModel, StopReason: "tool_use", Usage: map[string]any{},
		Content: []any{map[string]any{"type": "tool_use", "id": "t1", "name": "bash", "input": map[string]any{}}},
	}
	calls, err := ok.Tools()
	if err != nil || len(calls) != 1 || calls[0].Name != "bash" {
		t.Fatalf("valid: %v %v", calls, err)
	}

	bad := []Response{
		{ID: "", Model: config.APIBotModel, Usage: map[string]any{}},
		{ID: "x", Model: config.APIBotModel, Usage: map[string]any{}, Content: []any{"str"}},
		{ID: "x", Model: config.APIBotModel, Usage: map[string]any{}, StopReason: "tool_use"},
		{ID: "x", Model: config.APIBotModel, Usage: map[string]any{}, Content: []any{map[string]any{"type": "text"}}, StopReason: "tool_use"},
		{ID: "x", Model: config.APIBotModel, Usage: map[string]any{}, StopReason: "end_turn",
			Content: []any{map[string]any{"type": "tool_use", "id": "t", "name": "bash", "input": map[string]any{}}}},
		{ID: "x", Model: config.APIBotModel, Usage: map[string]any{}, StopReason: "tool_use",
			Content: []any{map[string]any{"type": "tool_use", "id": "t", "name": "web_search", "input": map[string]any{}}}},
		{ID: "x", Model: config.APIBotModel, Usage: map[string]any{}, StopReason: "tool_use",
			Content: []any{map[string]any{"type": "tool_use", "id": "t", "name": "bash", "input": "s"}}},
	}
	for i, r := range bad {
		if _, err := r.Tools(); err == nil {
			t.Errorf("case %d: want error", i)
		}
	}
}
