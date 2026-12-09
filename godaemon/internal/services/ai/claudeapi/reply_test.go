package claudeapi

import (
	"encoding/json"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/serdejson"
)

func TestParseUsageReadsIntegersOnly(t *testing.T) {
	var v any
	if err := serdejson.Unmarshal([]byte(`{"input_tokens":12,"output_tokens":3.5,"cache_read_input_tokens":7}`), &v); err != nil {
		t.Fatal(err)
	}
	u := ParseUsage(v)
	if u == nil || u.InputTokens == nil || *u.InputTokens != 12 {
		t.Fatalf("input_tokens = %+v", u)
	}
	if u.OutputTokens != nil {
		t.Error("a float output_tokens must read as absent, like serde as_i64")
	}
	if u.CacheReadInputTokens == nil || *u.CacheReadInputTokens != 7 || u.CacheCreationInputTokens != nil {
		t.Errorf("cache fields = %+v", u)
	}
	if ParseUsage(nil) != nil || ParseUsage("usage") != nil {
		t.Error("a non-object usage must read as absent")
	}
}

func TestMessageTextTakesTheFirstTextBlock(t *testing.T) {
	var v any
	if err := json.Unmarshal([]byte(`[{"type":"thinking","thinking":"x"},{"type":"text","text":"first"},{"type":"text","text":"second"}]`), &v); err != nil {
		t.Fatal(err)
	}
	if got := messageText(v.([]any)); got != "first" {
		t.Fatalf("messageText = %q; want first", got)
	}
	if got := messageText([]any{map[string]any{"type": "tool_use"}, "bare"}); got != "bare" {
		t.Fatalf("bare string block = %q; want bare", got)
	}
	if got := messageText(nil); got != "" {
		t.Fatalf("no blocks = %q; want empty", got)
	}
}
