package promptcache

import (
	"encoding/json"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports/portstest"
	"testing"
	"time"
)

var annotateNow = time.Date(2026, 9, 28, 15, 0, 0, 0, time.UTC)

func TestClaudeWithoutPromptCacheHasNoneAndWithItHasTheSlimReading(t *testing.T) {
	s := New(portstest.NewFakeClock(0))
	old := map[string]any{"id": "r-old", "status_json": `{"context_window":{"used_percentage":5}}`}
	s.Annotate(old, "claude", annotateNow, nil)
	if old["prompt_cache"] != nil {
		t.Fatalf("舊版 claude 應為 nil：%v", old["prompt_cache"])
	}
	fresh := map[string]any{"id": "r-new", "status_json": statusSample}
	s.Annotate(fresh, "claude", annotateNow, nil)
	pc, ok := fresh["prompt_cache"].(map[string]any)
	if !ok || pc["warm"] != true {
		t.Fatalf("prompt_cache = %v", fresh["prompt_cache"])
	}
}

func TestGrokAndNoRunCarryNothing(t *testing.T) {
	s := New(portstest.NewFakeClock(0))
	run := map[string]any{"id": "r-grok", "status_json": statusSample}
	s.Annotate(run, "grok", annotateNow, nil)
	if run["prompt_cache"] != nil {
		t.Fatalf("grok 不帶：%v", run["prompt_cache"])
	}
	s.Annotate(nil, "claude", annotateNow, nil)
}

func TestResumedOrCompactedZeroRedrawIsUnknownNotZeroPercent(t *testing.T) {
	s := New(portstest.NewFakeClock(0))
	raw := `{"session_id":"s1","_agm_context_invalidated":"s1","context_window":{"used_percentage":0,"total_input_tokens":0,"context_window_size":1000000,"current_usage":{"input_tokens":0}},"prompt_cache":{"warm":true,"ttl":"1h"}}`
	run := map[string]any{"id": "r-lead", "status_json": raw}
	s.Annotate(run, "claude", annotateNow, nil)
	var masked map[string]any
	if err := json.Unmarshal([]byte(run["status_json"].(string)), &masked); err != nil {
		t.Fatal(err)
	}
	ctx := masked["context_window"].(map[string]any)
	if masked[ContextUnknownKey] != true {
		t.Fatal("標記未設")
	}
	if ctx["used_percentage"] != nil || ctx["total_input_tokens"] != nil {
		t.Fatalf("遮罩錯誤：%v", ctx)
	}
	if ctx["context_window_size"] != float64(1000000) {
		t.Fatalf("視窗大小應保留：%v", ctx["context_window_size"])
	}
	pc := run["prompt_cache"].(map[string]any)
	if pc["context_used_pct"] != nil || pc["context_used_tokens"] != nil {
		t.Fatalf("讀數應為未知：%v", pc)
	}
	if pc["warm"] != true {
		t.Fatal("快取熱不受遮罩影響")
	}
	if raw == run["status_json"] {
		t.Fatal("遮罩應是副本")
	}
}

func TestARealReadingAfterTheBoundaryIsShownAsIs(t *testing.T) {
	s := New(portstest.NewFakeClock(0))
	real := `{"session_id":"s1","_agm_context_invalidated":"s1","context_window":{"used_percentage":15,"total_input_tokens":150000,"context_window_size":1000000},"prompt_cache":{"warm":true,"ttl":"1h"}}`
	run := map[string]any{"id": "r-real", "status_json": real}
	s.Annotate(run, "claude", annotateNow, nil)
	if run["status_json"] != real {
		t.Fatal("真讀數的 status_json 不改")
	}
	if pc := run["prompt_cache"].(map[string]any); pc["context_used_pct"] != 15.0 {
		t.Fatalf("pct = %v", pc["context_used_pct"])
	}
}

func TestCodexAnnotateUsesTheRememberedRolloutReading(t *testing.T) {
	s := New(portstest.NewFakeClock(0))
	u, _ := LastTokenCount(rollout)
	s.entries["r-codex-annotate"] = &entry{sessionID: "s", usage: &u}
	run := map[string]any{"id": "r-codex-annotate"}
	s.Annotate(run, "codex", time.UnixMilli(u.AtMs+3*3600_000), nil)
	pc := run["prompt_cache"].(map[string]any)
	if pc["source"] != "rollout_estimate" || pc["warm"] != true {
		t.Fatalf("pc = %v", pc)
	}
	if pc["expires_at"] != nil {
		t.Fatal("codex 沒有 TTL")
	}
	fresh := map[string]any{"id": "r-codex-unseen"}
	s.Annotate(fresh, "codex", annotateNow, nil)
	if fresh["prompt_cache"] != nil {
		t.Fatalf("沒讀過 rollout 應為 nil：%v", fresh["prompt_cache"])
	}
}

func TestClaudeRunsCarryTheResumeCacheEstimate(t *testing.T) {
	s := New(portstest.NewFakeClock(0))
	run := map[string]any{"id": "r", "status_json": `{"_agm_resume_cache":{"likely_expired":true,"estimated_cache_write_usd":0.6565}}`}
	s.Annotate(run, "claude", annotateNow, nil)
	rc, ok := run["resume_cache"].(map[string]any)
	if !ok || rc["likely_expired"] != true {
		t.Fatalf("resume_cache = %v", run["resume_cache"])
	}
	plain := map[string]any{"id": "r2", "status_json": statusSample}
	s.Annotate(plain, "claude", annotateNow, nil)
	if plain["resume_cache"] != nil {
		t.Fatalf("no estimate expected: %v", plain["resume_cache"])
	}
	codex := map[string]any{"id": "r3", "status_json": `{"_agm_resume_cache":{}}`}
	s.Annotate(codex, "codex", annotateNow, nil)
	if _, ok := codex["resume_cache"]; ok {
		t.Fatal("only claude carries the field")
	}
}
