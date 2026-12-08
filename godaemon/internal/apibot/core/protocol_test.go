package core

import (
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/serdejson"
)

func mustJSON(t *testing.T, raw string) any {
	t.Helper()
	v, err := serdejson.DecodeAny(raw)
	if err != nil {
		t.Fatalf("decode %s: %v", raw, err)
	}
	return v
}

func testOpts() Options {
	return Options{
		Model:                     config.APIBotModel,
		Effort:                    "medium",
		MaxTokens:                 4096,
		ClearToolUsesKeep:         3,
		ClearToolUsesClearAtLeast: 5000,
	}
}

func bodyString(t *testing.T, body map[string]any) string {
	t.Helper()
	s, err := serdejson.MarshalSortedString(body)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func TestOptionsValidationHandlesCompactAtInputTokens(t *testing.T) {
	opts := testOpts()
	if err := opts.Validate(); err != nil {
		t.Fatalf("valid: %v", err)
	}
	for _, v := range []uint32{50_000, 150_000, 900_000} {
		opts.CompactAtInputTokens = v
		if err := opts.Validate(); err != nil {
			t.Errorf("compact %d: %v", v, err)
		}
	}
	for _, v := range []uint32{49_999, 900_001} {
		opts.CompactAtInputTokens = v
		if opts.Validate() == nil {
			t.Errorf("compact %d: want error", v)
		}
	}
	opts.CompactAtInputTokens = 0

	opts.ClearToolUsesAtInputTokens = 20_000
	if err := opts.Validate(); err != nil {
		t.Errorf("clear 20000: %v", err)
	}
	opts.ClearToolUsesAtInputTokens = 19_999
	if opts.Validate() == nil {
		t.Error("clear 19999: want error")
	}
	opts.ClearToolUsesAtInputTokens = 900_001
	if opts.Validate() == nil {
		t.Error("clear 900001: want error")
	}
	opts.ClearToolUsesAtInputTokens = 100_000
	opts.ClearToolUsesKeep = 0
	if opts.Validate() == nil {
		t.Error("keep 0: want error")
	}
	opts.ClearToolUsesKeep = 3
	opts.ClearToolUsesClearAtLeast = 500
	if opts.Validate() == nil {
		t.Error("clear_at_least 500: want error")
	}
	opts.ClearToolUsesClearAtLeast = 5000
	if err := opts.Validate(); err != nil {
		t.Errorf("final: %v", err)
	}
}

func TestContextManagementIncludedOnlyWhenCompactionOrClearEnabled(t *testing.T) {
	system := "system"
	messages := []Message{{Role: "user", Content: "hello"}}
	opts := testOpts()

	if _, ok := Request(opts, system, messages)["context_management"]; ok {
		t.Fatal("context_management present with nothing enabled")
	}

	opts.CompactAtInputTokens = 150_000
	cm := Request(opts, system, messages)["context_management"].(map[string]any)
	edits := cm["edits"].([]any)
	if len(edits) != 1 {
		t.Fatalf("edits = %d, want 1", len(edits))
	}
	e := edits[0].(map[string]any)
	if e["type"] != "compact_20260112" || e["instructions"] != CompactInstructions {
		t.Errorf("compact edit = %v", e)
	}
	if e["trigger"].(map[string]any)["value"] != uint32(150_000) {
		t.Errorf("compact trigger = %v", e["trigger"])
	}

	opts.CompactAtInputTokens = 0
	opts.ClearToolUsesAtInputTokens = 100_000
	cm = Request(opts, system, messages)["context_management"].(map[string]any)
	edits = cm["edits"].([]any)
	if len(edits) != 1 {
		t.Fatalf("clear edits = %d, want 1", len(edits))
	}
	e = edits[0].(map[string]any)
	if e["type"] != "clear_tool_uses_20250919" ||
		e["trigger"].(map[string]any)["value"] != uint32(100_000) ||
		e["keep"].(map[string]any)["value"] != uint32(3) ||
		e["clear_at_least"].(map[string]any)["value"] != uint32(5000) {
		t.Errorf("clear edit = %v", e)
	}

	opts.CompactAtInputTokens = 150_000
	edits = Request(opts, system, messages)["context_management"].(map[string]any)["edits"].([]any)
	if len(edits) != 2 || edits[0].(map[string]any)["type"] != "compact_20260112" || edits[1].(map[string]any)["type"] != "clear_tool_uses_20250919" {
		t.Errorf("both edits = %v", edits)
	}

	opts.CompactAtInputTokens = 0
	opts.ClearToolUsesAtInputTokens = 0
	manual := []Message{{Role: "user", Content: "/compact"}}
	edits = Request(opts, system, manual)["context_management"].(map[string]any)["edits"].([]any)
	if len(edits) != 1 {
		t.Fatalf("manual edits = %d, want 1", len(edits))
	}
	e = edits[0].(map[string]any)
	if e["type"] != "compact_20260112" || e["trigger"].(map[string]any)["value"] != uint32(1) {
		t.Errorf("manual compact = %v", e)
	}
}

func TestThinkingBlocksBeforeCompactionAreStripped(t *testing.T) {
	system := "system"
	messages := []Message{
		{Role: "user", Content: "first question"},
		{Role: "assistant", Content: mustJSON(t, `[
			{"type":"thinking","thinking":"early reasoning","signature":"sig1"},
			{"type":"text","text":"early reply"}]`)},
		{Role: "user", Content: "second question"},
		{Role: "assistant", Content: mustJSON(t, `[
			{"type":"thinking","thinking":"reasoning before compaction","signature":"sig2"},
			{"type":"compaction","content":"summary of conversation"},
			{"type":"thinking","thinking":"fresh reasoning after compaction","signature":"sig3"},
			{"type":"text","text":"fresh reply"}]`)},
		{Role: "user", Content: "third question"},
	}
	opts := testOpts()
	opts.CompactAtInputTokens = 150_000
	sent := Request(opts, system, messages)["messages"].([]any)

	if len(sent) != 2 {
		t.Fatalf("sent = %d messages, want 2", len(sent))
	}
	t2 := sent[0].(map[string]any)["content"].([]any)
	if len(t2) != 3 {
		t.Fatalf("turn2 blocks = %d, want 3", len(t2))
	}
	if b := t2[0].(map[string]any); b["type"] != "compaction" || b["content"] != "summary of conversation" {
		t.Errorf("block0 = %v", b)
	}
	if b := t2[1].(map[string]any); b["type"] != "thinking" || b["thinking"] != "fresh reasoning after compaction" {
		t.Errorf("block1 = %v", b)
	}
	if b := t2[2].(map[string]any); b["type"] != "text" || b["text"] != "fresh reply" {
		t.Errorf("block2 = %v", b)
	}
	if sent[1].(map[string]any)["role"] != "user" {
		t.Errorf("turn3 role = %v", sent[1])
	}
	t3 := sent[1].(map[string]any)["content"].([]any)
	if b := t3[0].(map[string]any); b["type"] != "text" || b["text"] != "third question" {
		t.Errorf("turn3 block = %v", b)
	}
}

func TestPruneMessagesKeepsOnlyLatestCompactionAndPreservesToolPairs(t *testing.T) {
	messages := []Message{
		{Role: "user", Content: "q1"},
		{Role: "assistant", Content: mustJSON(t, `[{"type":"compaction","content":"summary 1"},{"type":"text","text":"a1"}]`)},
		{Role: "user", Content: "q2"},
		{Role: "assistant", Content: mustJSON(t, `[
			{"type":"thinking","thinking":"old thinking","signature":"sig_old"},
			{"type":"compaction","content":"summary 2"},
			{"type":"tool_use","id":"t1","name":"bash","input":{"command":"ls"}}]`)},
		{Role: "user", Content: mustJSON(t, `[{"type":"tool_result","tool_use_id":"t1","content":"file.txt","is_error":false}]`)},
	}
	pruned := PruneMessagesForCompaction(messages)
	if len(pruned) != 2 {
		t.Fatalf("pruned = %d, want 2: %v", len(pruned), pruned)
	}
	if pruned[0].Role != "assistant" {
		t.Fatalf("role0 = %s", pruned[0].Role)
	}
	ab := pruned[0].Content.([]any)
	if len(ab) != 2 {
		t.Fatalf("asst blocks = %d, want 2", len(ab))
	}
	if b := ab[0].(map[string]any); b["type"] != "compaction" || b["content"] != "summary 2" {
		t.Errorf("asst0 = %v", b)
	}
	if b := ab[1].(map[string]any); b["type"] != "tool_use" || b["id"] != "t1" {
		t.Errorf("asst1 = %v", b)
	}
	if pruned[1].Role != "user" {
		t.Fatalf("role1 = %s", pruned[1].Role)
	}
	ub := pruned[1].Content.([]any)
	if b := ub[0].(map[string]any); b["type"] != "tool_result" || b["tool_use_id"] != "t1" {
		t.Errorf("user0 = %v", b)
	}
}

func TestOneHourCacheTTLMarksEveryBreakpointWithTTL1h(t *testing.T) {
	messages := []Message{{Role: "user", Content: "hello"}}
	opts := testOpts()
	five := bodyString(t, Request(opts, "system", messages))
	if !strings.Contains(five, `"cache_control":{"type":"ephemeral"}`) || strings.Contains(five, "1h") {
		t.Fatalf("5m body = %s", five)
	}
	opts.CacheTTL1h = true
	hour := bodyString(t, Request(opts, "system", messages))
	marks := strings.Count(hour, "cache_control")
	if strings.Count(hour, `"cache_control":{"ttl":"1h","type":"ephemeral"}`) != marks {
		t.Fatalf("not every breakpoint carries 1h: %s", hour)
	}
	if marks < 2 {
		t.Fatalf("breakpoints = %d, want >= 2", marks)
	}
}

func TestEffortLevelsDowngradeCorrectly(t *testing.T) {
	cases := map[string]string{
		"max":     "xhigh",
		"xhigh":   "high",
		"high":    "medium",
		"medium":  "low",
		"low":     "low",
		"HIGH":    "medium",
		"unknown": "medium",
	}
	for in, want := range cases {
		if got := LowerEffortLevel(in); got != want {
			t.Errorf("LowerEffortLevel(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestWebToolsIncludedWhenEnabled(t *testing.T) {
	messages := []Message{{Role: "user", Content: "hello"}}
	opts := testOpts()
	tools := Request(opts, "system", messages)["tools"].([]any)
	if len(tools) != 2 {
		t.Fatalf("tools = %d, want 2", len(tools))
	}

	opts.WebSearch = true
	tools = Request(opts, "system", messages)["tools"].([]any)
	if len(tools) != 3 || tools[2].(map[string]any)["type"] != "web_search_20260209" {
		t.Fatalf("with web_search = %v", tools)
	}

	opts.WebFetch = true
	tools = Request(opts, "system", messages)["tools"].([]any)
	if len(tools) != 4 || tools[3].(map[string]any)["type"] != "web_fetch_20260209" {
		t.Fatalf("with web_fetch = %v", tools)
	}
}
