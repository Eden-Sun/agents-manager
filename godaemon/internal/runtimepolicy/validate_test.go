package runtimepolicy

import (
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

func reasonField(t *testing.T, e *ports.LcError) (string, string) {
	t.Helper()
	if e == nil || e.Kind != ports.LcBadValue {
		t.Fatalf("want bad_value, got %v", e)
	}
	r, _ := e.Body["reason"].(string)
	f, _ := e.Body["field"].(string)
	return r, f
}

func obj(kv ...any) map[string]any {
	m := map[string]any{}
	for i := 0; i < len(kv); i += 2 {
		m[kv[i].(string)] = kv[i+1]
	}
	return m
}

func TestRoleValuesAreCheckedAndUnknownFieldsRefused(t *testing.T) {
	if _, e := ValidateRole("manager", obj("keep_warm", true, "keep_warm_after_min", 30.0)); e != nil {
		t.Fatal(e)
	}
	_, e := ValidateRole("manager", obj("bogus", 1.0))
	if r, _ := reasonField(t, e); r != "invalid_runtime_policy" {
		t.Fatal(r)
	}
	_, e = ValidateRole("manager", "x")
	if r, _ := reasonField(t, e); r != "invalid_runtime_policy" {
		t.Fatal(r)
	}
	for _, c := range []struct {
		v     map[string]any
		field string
	}{
		{obj("context_tokens", 1000.0), "context_tokens"},
		{obj("keep_warm_after_min", 60.0), "keep_warm_after_min"},
		{obj("keep_warm_after_min", 30.0, "hot_compact_after_min", 30.0), "hot_compact_after_min"},
		{obj("hot_compact_min_pct", 101.0), "hot_compact_min_pct"},
	} {
		_, e := ValidateRole("manager", c.v)
		if r, f := reasonField(t, e); r != "invalid_runtime_policy" || f != c.field {
			t.Errorf("%v: %s/%s", c.v, r, f)
		}
	}
	_, e = ValidateRole("advisor", obj("keep_warm_after_min", 99.0))
	if e.Body["role"] != "advisor" {
		t.Fatalf("錯誤要帶上是哪個角色: %v", e.Body)
	}
}

func TestBotOverrideUsesTheKindWindowAndTTL(t *testing.T) {
	_, e := ValidateBot("codex", "gpt-6-luna", obj("context_tokens", 512000.0))
	if r, _ := reasonField(t, e); r != "context_out_of_range" {
		t.Fatal(r)
	}
	for _, c := range []struct {
		kind, model string
		v           map[string]any
	}{
		{"claude", "claude-x", obj("context_tokens", 1000000.0)},
		{"claude", "haiku", obj("context_tokens", 512000.0)},
		{"claude", "opus", obj("context_tokens", 512000.0)},
		{"agy", "", obj("context_tokens", 400000.0)},
		{"codex", "gpt-6", obj("context_tokens", 400000.0)},
		{"claude", "opus", obj("keep_warm_after_min", 59.0)},
	} {
		if _, e := ValidateBot(c.kind, c.model, c.v); e != nil {
			t.Errorf("%s %s %v: %v", c.kind, c.model, c.v, e)
		}
	}
	if _, e := ValidateBot("claude", "", obj("context_tokens", 300000.0)); e == nil {
		t.Fatal("a claude context above the base window needs a model")
	}
	_, e = ValidateBot("agy", "", obj("context_tokens", 1200000.0))
	if r, _ := reasonField(t, e); r != "context_out_of_range" {
		t.Fatal(r)
	}
	_, e = ValidateBot("claude", "opus", obj("keep_warm_after_min", 60.0))
	if _, f := reasonField(t, e); f != "keep_warm_after_min" {
		t.Fatal(f)
	}
}
