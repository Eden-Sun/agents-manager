package promptcache

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
)

const statusSample = `{"version":"2.1.289","cwd":"/secret/path","transcript_path":"/x",
        "context_window":{"used_percentage":45,"context_window_size":1000000,"total_input_tokens":9999999,
          "current_usage":{"input_tokens":1000,"cache_creation_input_tokens":8000,"cache_read_input_tokens":441000}},
        "prompt_cache":{"warm":true,"expires_at":1791119812,"ttl":"1h","hit_ratio":0.994,"recache_tokens_if_cold":459258,"misses":0,
          "miss_causes":{},"last_miss_cause":null,"cache_write_tokens":434165,"requests":213,"caching_observed":true}}`

func claudeStatus(version, window string) string {
	return fmt.Sprintf(`{"version":"%s","prompt_cache":{"warm":true},"context_window":%s}`, version, window)
}

func TestCodexUsageBecomesAnEstimateWithContextAndHitRatio(t *testing.T) {
	u, _ := LastTokenCount(rollout)
	hot := FromCodexUsage(u, ip(3600), u.AtMs+10*60_000)
	if hot["source"] != "rollout_estimate" || hot["warm"] != true {
		t.Fatalf("hot = %v", hot)
	}
	if hot["expires_at"] != u.AtMs/1000+3600 {
		t.Fatalf("expires_at = %v", hot["expires_at"])
	}
	if hot["recache_tokens_if_cold"] != int64(17667) || hot["hit_ratio"] != 0.739 {
		t.Fatalf("recache/hit = %v %v", hot["recache_tokens_if_cold"], hot["hit_ratio"])
	}
	if hot["context_used_pct"] != 6.8 || hot["context_used_tokens"] != int64(17667) || hot["context_size"] != int64(258400) {
		t.Fatalf("context = %v %v %v", hot["context_used_pct"], hot["context_used_tokens"], hot["context_size"])
	}
	if FromCodexUsage(u, ip(3600), u.AtMs+61*60_000)["warm"] != false {
		t.Fatal("超過 TTL 應冷")
	}
	never := FromCodexUsage(u, nil, u.AtMs+24*3600_000)
	if never["warm"] != true || never["expires_at"] != nil || never["ttl_secs"] != nil {
		t.Fatalf("無 TTL 應一直熱：%v", never)
	}
	if never["hit_ratio"] != 0.739 {
		t.Fatalf("hit = %v", never["hit_ratio"])
	}
}

func TestClaudeStatuslineIsSlimmedDownWithoutTheRawJSON(t *testing.T) {
	v := FromStatusline(statusSample)
	if v["source"] != "statusline" || v["warm"] != true {
		t.Fatalf("v = %v", v)
	}
	checks := map[string]any{
		"expires_at":             int64(1791119812),
		"ttl_secs":               int64(3600),
		"recache_tokens_if_cold": int64(459258),
		"hit_ratio":              0.994,
		"context_used_pct":       45.0,
		"context_used_tokens":    int64(450000),
		"context_size":           int64(1000000),
	}
	for k, want := range checks {
		if v[k] != want {
			t.Fatalf("%s = %v want %v", k, v[k], want)
		}
	}
	raw, _ := json.Marshal(v)
	s := string(raw)
	if strings.Contains(s, "/secret/path") || strings.Contains(s, "cache_write_tokens") || strings.Contains(s, "miss_causes") {
		t.Fatalf("原文外洩：%s", s)
	}
}

func TestClaude2_1_336PercentageIsTheTokensOverTheWindowNotUsedPercentage(t *testing.T) {
	v := FromStatusline(claudeStatus("2.1.336", `{"used_percentage":71,"context_window_size":1000000,"total_input_tokens":285000}`))
	if v["context_used_tokens"] != int64(285000) || v["context_size"] != int64(1000000) || v["context_used_pct"] != 28.5 {
		t.Fatalf("v = %v", v)
	}
}

func TestClaude2_1_336WithoutTokensHasNoPercentageAndNoReversal(t *testing.T) {
	v := FromStatusline(claudeStatus("2.1.336", `{"used_percentage":71,"context_window_size":1000000}`))
	if v["context_used_tokens"] != nil || v["context_used_pct"] != nil {
		t.Fatalf("v = %v", v)
	}
	compacted := FromStatusline(claudeStatus("2.1.336", `{"used_percentage":null,"context_window_size":1000000,"current_usage":{"input_tokens":0}}`))
	if compacted["context_used_tokens"] != nil || compacted["context_used_pct"] != nil {
		t.Fatalf("compacted = %v", compacted)
	}
}

func TestClaude2_1_335ReversesTokensFromItsPercentageWhenNothingElseIsThere(t *testing.T) {
	v := FromStatusline(claudeStatus("2.1.335", `{"used_percentage":37,"context_window_size":1000000}`))
	if v["context_used_tokens"] != int64(370000) || v["context_used_pct"] != 37.0 {
		t.Fatalf("v = %v", v)
	}
}

func TestCurrentUsageBeatsTotalInputTokensForTheTokens(t *testing.T) {
	v := FromStatusline(claudeStatus("2.1.336", `{"used_percentage":14,"context_window_size":1000000,"total_input_tokens":999,"current_usage":{"input_tokens":3415,"cache_creation_input_tokens":0,"cache_read_input_tokens":140185}}`))
	if v["context_used_tokens"] != int64(143600) || v["context_used_pct"] != 14.4 {
		t.Fatalf("v = %v", v)
	}
}

func TestClaudePctIsLegacyWhenTheVersionIsMissingOrUnreadable(t *testing.T) {
	cases := map[string]bool{
		`{}`:                        true,
		`{"version":"banana"}`:      true,
		`{"version":"2.1.336"}`:     false,
		`{"version":"2.1.336.1"}`:   false,
		`{"version":"2.1.335"}`:     true,
		`{"version":"[2.1.289] x"}`: true,
	}
	for raw, want := range cases {
		m, ok := decodeObject(raw)
		if !ok {
			t.Fatalf("decode %s", raw)
		}
		if got := ClaudePctIsLegacy(m); got != want {
			t.Fatalf("%s legacy = %v want %v", raw, got, want)
		}
	}
}

func TestAZeroWithoutTheBoundaryIsLeftAlone(t *testing.T) {
	plain := `{"session_id":"s1","context_window":{"used_percentage":0,"total_input_tokens":0}}`
	if _, ok := MaskInvalidatedContext(plain); ok {
		t.Fatal("沒有界線的 0 不動")
	}
	if _, ok := MaskInvalidatedContext("not json"); ok {
		t.Fatal("非 JSON 不動")
	}
	if _, ok := MaskInvalidatedContext(`{"_agm_context_invalidated":"s1"}`); ok {
		t.Fatal("沒有 context_window 可遮")
	}
}

func TestATTLThatIsNotASCIIOrOverflowsIsUnknownNotAPanic(t *testing.T) {
	for _, ttl := range []string{"5分", "分", "9000000000000000h", "", "0m", "-5m", "1d"} {
		raw := fmt.Sprintf(`{"prompt_cache":{"ttl":%q}}`, ttl)
		if v := FromStatusline(raw); v["ttl_secs"] != nil {
			t.Fatalf("%q ttl_secs = %v", ttl, v["ttl_secs"])
		}
	}
}

func TestTTLNumericSecondsAndUnitsAreRead(t *testing.T) {
	cases := map[string]int64{`300`: 300, `"5m"`: 300, `"1h"`: 3600, `"300s"`: 300, `" 2h "`: 7200}
	for lit, want := range cases {
		raw := fmt.Sprintf(`{"prompt_cache":{"ttl":%s}}`, lit)
		if v := FromStatusline(raw); v["ttl_secs"] != want {
			t.Fatalf("%s = %v want %d", lit, v["ttl_secs"], want)
		}
	}
}

func TestStatuslineWithoutPromptCacheIsNil(t *testing.T) {
	if FromStatusline(`{"version":"2.1.280","context_window":{"used_percentage":5}}`) != nil {
		t.Fatal("舊版 claude 沒有 prompt_cache")
	}
	if FromStatusline("not json") != nil {
		t.Fatal("非 JSON 回 nil")
	}
}
