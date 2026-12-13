package hookrecv

import "testing"

func TestClaudeHooksCarryModelAndWindowSize(t *testing.T) {
	cases := []struct {
		name      string
		raw       string
		want      Type
		wantModel string
		wantSize  int64
	}{
		{"stop", `{"hook_event_name":"Stop","session_id":"s1","prompt_id":"p1","model":"claude-opus-5-5","context_window":{"context_window_size":1000000}}`, TurnComplete, "claude-opus-5-5", 1000000},
		{"pre tool", `{"hook_event_name":"PreToolUse","session_id":"s1","tool_name":"Bash","model":"claude-sonnet-5-5","context_window":{"context_window_size":200000}}`, Ignore, "claude-sonnet-5-5", 200000},
		{"post tool", `{"hook_event_name":"PostToolUse","session_id":"s1","tool_name":"Bash","tool_response":{},"model":"claude-sonnet-5-5","context_window":{"context_window_size":200000}}`, Ignore, "claude-sonnet-5-5", 200000},
		{"permission object model", `{"hook_event_name":"PermissionRequest","session_id":"s1","tool_name":"Bash","model":{"id":"claude-haiku-5-5"},"context_window":{"context_window_size":500000}}`, Ignore, "claude-haiku-5-5", 500000},
	}
	for _, c := range cases {
		k := wantType(t, "claude", c.raw, c.want)
		if k.Model == nil || *k.Model != c.wantModel {
			t.Fatalf("%s: model = %v, want %s", c.name, val(k.Model), c.wantModel)
		}
		if k.ContextWindowSize == nil || *k.ContextWindowSize != c.wantSize {
			t.Fatalf("%s: size = %v, want %d", c.name, k.ContextWindowSize, c.wantSize)
		}
	}
}

func TestClaudeHooksWithoutModelFieldsKeepClassifying(t *testing.T) {
	for _, c := range []struct {
		raw  string
		want Type
	}{
		{`{"hook_event_name":"Stop","session_id":"s1","prompt_id":"p1","last_assistant_message":"ok"}`, TurnComplete},
		{`{"hook_event_name":"PreToolUse","session_id":"s1","tool_name":"Bash"}`, Ignore},
		{`{"hook_event_name":"PostToolUse","session_id":"s1","tool_name":"Bash","tool_response":{}}`, Ignore},
		{`{"hook_event_name":"PermissionRequest","session_id":"s1","tool_name":"Bash"}`, Ignore},
	} {
		k := wantType(t, "claude", c.raw, c.want)
		if k.Model != nil || k.ContextWindowSize != nil {
			t.Fatalf("legacy payload %s gained model info: model=%v size=%v", c.raw, val(k.Model), k.ContextWindowSize)
		}
	}
}

func TestMalformedModelFieldsAreIgnored(t *testing.T) {
	cases := []struct {
		raw       string
		wantModel *string
		wantSize  *int64
	}{
		{`{"hook_event_name":"Stop","session_id":"s1","prompt_id":"p1","model":123,"context_window":{"context_window_size":1000000}}`, nil, ptrOf[int64](1000000)},
		{`{"hook_event_name":"Stop","session_id":"s1","prompt_id":"p1","model":"  ","context_window":{"context_window_size":1000000}}`, nil, ptrOf[int64](1000000)},
		{`{"hook_event_name":"Stop","session_id":"s1","prompt_id":"p1","model":"m","context_window":"x"}`, ptr("m"), nil},
		{`{"hook_event_name":"Stop","session_id":"s1","prompt_id":"p1","model":"m","context_window":{"context_window_size":"1000000"}}`, ptr("m"), nil},
		{`{"hook_event_name":"Stop","session_id":"s1","prompt_id":"p1","model":"m","context_window":{"context_window_size":0}}`, ptr("m"), nil},
		{`{"hook_event_name":"Stop","session_id":"s1","prompt_id":"p1","model":"m","context_window":{"context_window_size":-5}}`, ptr("m"), nil},
		{`{"hook_event_name":"Stop","session_id":"s1","prompt_id":"p1","model":"m","context_window":{"context_window_size":1.5}}`, ptr("m"), nil},
	}
	for _, c := range cases {
		k := wantType(t, "claude", c.raw, TurnComplete)
		if !samePtr(k.Model, c.wantModel) {
			t.Fatalf("%s: model = %v, want %v", c.raw, val(k.Model), val(c.wantModel))
		}
		if !samePtr(k.ContextWindowSize, c.wantSize) {
			t.Fatalf("%s: size = %v, want %v", c.raw, k.ContextWindowSize, c.wantSize)
		}
	}
	k := kindOf(t, "codex", `{"hook_event_name":"Stop","session_id":"s1","model":"gpt-x","context_window":{"context_window_size":1000000}}`)
	if k.Model != nil || k.ContextWindowSize != nil {
		t.Fatalf("non-claude provider must not gain model info, got %v %v", val(k.Model), k.ContextWindowSize)
	}
}

func ptrOf[T any](v T) *T { return &v }

func samePtr[T comparable](a, b *T) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return *a == *b
}
