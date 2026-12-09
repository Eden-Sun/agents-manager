package timeline

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/serdejson"
)

func probeLookup(model string) (OpenAIPrice, bool) {
	if model == "probe-openai" {
		return OpenAIPrice{Input: 250_000, CacheWrite: 312_500, CacheRead: 25_000, Output: 2_000_000, LongContextOver: 272_000}, true
	}
	return OpenAIPrice{}, false
}

func sptr(s string) *string { return &s }

func iptr(n int64) *int64 { return &n }

func uptr(n uint64) *uint64 { return &n }

func mustAsMap(t *testing.T, v any) map[string]any {
	t.Helper()
	m, ok := v.(map[string]any)
	if !ok {
		t.Fatalf("not an object: %#v", v)
	}
	return m
}

func mustAsList(t *testing.T, v any) []any {
	t.Helper()
	l, ok := v.([]any)
	if !ok {
		t.Fatalf("not a list: %#v", v)
	}
	return l
}

func TestRustEmptyTurnSummaryDoesNotPanic(t *testing.T) {
	got := Build(Turn{BotID: "b1", TurnID: "t1", Status: "queued", CreatedAt: "2026-11-15T01:00:00.000Z", Model: "claude-opus-5-5", CacheTTLSecs: 300}, nil)
	if got["bot_id"] != "b1" || got["turn_id"] != "t1" || got["status"] != "queued" || got["total_cost_usd"] != 0.0 {
		t.Fatalf("header %v", got)
	}
	tl := mustAsList(t, got["timeline"])
	if len(tl) != 1 || mustAsMap(t, tl[0])["type"] != "turn_end" || mustAsMap(t, tl[0])["status"] != "queued" {
		t.Fatalf("timeline %v", tl)
	}
}

func TestRustBreakdownWithCompactionAndMessageIterations(t *testing.T) {
	usage := `{"duration_ms":1500,"stop_reason":"end_turn","iterations":[{"type":"compaction","input_tokens":50,"cache_creation_input_tokens":100000,"cache_read_input_tokens":0,"output_tokens":4000},{"type":"message","input_tokens":10,"cache_creation_input_tokens":1000,"cache_read_input_tokens":20000,"output_tokens":500}]}`
	sess := "sess-1"
	got := Build(Turn{
		BotID: "b-comp", TurnID: "t-comp", Status: "completed", CreatedAt: "2026-11-15T02:00:00.000Z",
		CompletedAt: sptr("2026-11-15T02:00:02.000Z"), Model: "claude-opus-5-5", CacheTTLSecs: 300, DurationMS: uptr(2000),
		Attempts: []Attempt{{ID: "att-1", SessionID: &sess, Ordinal: 0, RequestedSpeed: "standard", ActualSpeed: sptr("standard"), State: "recorded", UsageRaw: sptr(usage), ReservedMicro: 10_000, EstimatedMicro: iptr(58544), CreatedAt: "2026-11-15T02:00:00.000Z", FinishedAt: sptr("2026-11-15T02:00:01.500Z")}},
	}, nil)
	bd := mustAsMap(t, mustAsMap(t, got["summary"])["breakdown"])
	for _, k := range []string{"compaction", "input", "cache_read", "cache_write", "output"} {
		if mustAsMap(t, bd[k])["tokens"].(uint64) == 0 {
			t.Fatalf("%s tokens = 0", k)
		}
	}
	if mustAsMap(t, bd["compaction"])["cost_usd"].(float64) <= 0 {
		t.Fatal("compaction cost must be positive")
	}
	tl := mustAsList(t, got["timeline"])
	if len(tl) != 3 || mustAsMap(t, tl[0])["iteration_type"] != "compaction" || mustAsMap(t, tl[1])["iteration_type"] != "message" || mustAsMap(t, tl[2])["type"] != "turn_end" {
		t.Fatalf("timeline %v", tl)
	}
}

func TestRustCacheMissRewriteSuggestionGenerated(t *testing.T) {
	usage := `{"input_tokens":100,"output_tokens":100,"cache_creation_input_tokens":50000,"cache_read_input_tokens":0,"duration_ms":2000,"stop_reason":"end_turn"}`
	got := Build(Turn{
		BotID: "b-cold", TurnID: "t-cold", Status: "completed", CreatedAt: "2026-11-15T03:00:00.000Z",
		CompletedAt: sptr("2026-11-15T03:00:02.000Z"), Model: "claude-opus-5-5", CacheTTLSecs: 300, DurationMS: uptr(2000),
		Attempts: []Attempt{{ID: "att-cold", Ordinal: 0, RequestedSpeed: "standard", State: "recorded", UsageRaw: sptr(usage), ReservedMicro: 50_000, EstimatedMicro: iptr(25240), CreatedAt: "2026-11-15T03:00:00.000Z", FinishedAt: sptr("2026-11-15T03:00:02.000Z")}},
	}, nil)
	largest := mustAsMap(t, mustAsMap(t, got["summary"])["largest_item"])
	if largest["category"] != "cache_write" || largest["label"] != "快取寫入" {
		t.Fatalf("largest %v", largest)
	}
	found := false
	for _, s := range mustAsList(t, mustAsMap(t, got["summary"])["suggestions"]) {
		if strings.Contains(s.(string), "快取冷掉重寫花費") {
			found = true
		}
	}
	if !found {
		t.Fatal("cache-miss suggestion missing")
	}
}

func TestRustToolsTimelineWithRecordedToolsAndFallback(t *testing.T) {
	usage := `{"input_tokens":200,"output_tokens":50,"cache_creation_input_tokens":0,"cache_read_input_tokens":1000,"stop_reason":"tool_use","duration_ms":1100,"tools":[{"name":"bash","duration_ms":320,"is_error":false},{"name":"read_file","duration_ms":15,"is_error":true}]}`
	got := Build(Turn{
		BotID: "b-tools", TurnID: "t-tools", Status: "completed", CreatedAt: "2026-11-15T04:00:00.000Z",
		CompletedAt: sptr("2026-11-15T04:00:02.000Z"), Model: "claude-opus-5-5", CacheTTLSecs: 300, DurationMS: uptr(2000),
		Attempts: []Attempt{{ID: "att-tools", Ordinal: 0, RequestedSpeed: "standard", State: "recorded", UsageRaw: sptr(usage), ReservedMicro: 10_000, EstimatedMicro: iptr(1100), CreatedAt: "2026-11-15T04:00:00.000Z", FinishedAt: sptr("2026-11-15T04:00:01.100Z")}},
	}, nil)
	tl := mustAsList(t, got["timeline"])
	if len(tl) != 4 {
		t.Fatalf("len %d", len(tl))
	}
	bash := mustAsMap(t, tl[1])
	read := mustAsMap(t, tl[2])
	if bash["type"] != "tool" || bash["name"] != "bash" || bash["duration_ms"] != uint64(320) || bash["is_error"] != false {
		t.Fatalf("bash %v", bash)
	}
	if read["name"] != "read_file" || read["duration_ms"] != uint64(15) || read["is_error"] != true {
		t.Fatalf("read %v", read)
	}
	if mustAsMap(t, tl[3])["type"] != "turn_end" {
		t.Fatal("turn_end missing")
	}
}

func TestRustToolsTimelineFallbackFromCheckpoint(t *testing.T) {
	usage := `{"input_tokens":150,"output_tokens":40,"cache_creation_input_tokens":0,"cache_read_input_tokens":500,"stop_reason":"tool_use"}`
	cp := mustDecodeTL(t, `{"responses":[{"stop_reason":"tool_use","content":[{"type":"text","text":"let me search"},{"type":"tool_use","id":"tu_1","name":"search_code"}]}],"messages":[{"role":"user","content":[{"type":"tool_result","tool_use_id":"tu_1","content":"found 1 result","is_error":false}]}]}`)
	got := Build(Turn{
		BotID: "b-old", TurnID: "t-old", Status: "completed", CreatedAt: "2026-11-15T05:00:00.000Z",
		CompletedAt: sptr("2026-11-15T05:00:02.000Z"), Model: "claude-opus-5-5", CacheTTLSecs: 300, DurationMS: uptr(2000),
		Attempts:   []Attempt{{ID: "att-old", SessionID: sptr("sess-old"), Ordinal: 0, RequestedSpeed: "standard", State: "recorded", UsageRaw: sptr(usage), ReservedMicro: 5_000, EstimatedMicro: iptr(1000), CreatedAt: "2026-11-15T05:00:00.000Z", FinishedAt: sptr("2026-11-15T05:00:01.000Z")}},
		Checkpoint: cp,
	}, nil)
	tl := mustAsList(t, got["timeline"])
	if len(tl) != 3 {
		t.Fatalf("len %d", len(tl))
	}
	item := mustAsMap(t, tl[1])
	if item["type"] != "tool" || item["name"] != "search_code" || item["duration_ms"] != nil || item["is_error"] != false {
		t.Fatalf("fallback tool %v", item)
	}
}

func mustDecodeTL(t *testing.T, raw string) any {
	t.Helper()
	v, err := serdejson.DecodeAny(raw)
	if err != nil {
		t.Fatal(err)
	}
	return v
}

func TestRustTimelineGoldenMatchesRustOutputBytes(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("testdata", "timeline_golden.json"))
	if err != nil {
		t.Fatal(err)
	}
	doc := mustDecodeTL(t, string(raw))
	cases := mustAsList(t, mustAsMap(t, doc)["cases"])
	if len(cases) == 0 {
		t.Fatal("no golden cases")
	}
	for _, c := range cases {
		entry := mustAsMap(t, c)
		name := entry["name"].(string)
		want := entry["out"].(string)
		got := Build(turnFromGolden(t, mustAsMap(t, entry["in"])), probeLookup)
		b, err := serdejson.MarshalSorted(got)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if string(b) != want {
			t.Fatalf("%s:\n got:  %s\n want: %s", name, b, want)
		}
	}
}

func optStrOf(v any) *string {
	if s, ok := v.(string); ok {
		return &s
	}
	return nil
}

func turnFromGolden(t *testing.T, in map[string]any) Turn {
	t.Helper()
	ttl, _ := asU64(in["cache_ttl_secs"])
	fast, _ := in["bot_fast"].(bool)
	turn := Turn{
		BotID:        in["bot_id"].(string),
		TurnID:       in["turn_id"].(string),
		Status:       in["turn_status"].(string),
		CreatedAt:    in["turn_created_at"].(string),
		CompletedAt:  optStrOf(in["turn_completed_at"]),
		StartError:   optStrOf(in["turn_start_error"]),
		Model:        in["model"].(string),
		BotFast:      fast,
		CacheTTLSecs: int64(ttl),
		Checkpoint:   in["checkpoint"],
	}
	if d, ok := asU64(in["turn_duration_ms"]); ok {
		turn.DurationMS = &d
	}
	for _, av := range mustAsList(t, in["attempts"]) {
		a := mustAsMap(t, av)
		ord, _ := asI64(a["ordinal"])
		att := Attempt{
			ID:             a["id"].(string),
			SessionID:      optStrOf(a["session_id"]),
			Ordinal:        ord,
			RequestedSpeed: a["requested_speed"].(string),
			ActualSpeed:    optStrOf(a["actual_speed"]),
			State:          a["state"].(string),
			ReservedMicro:  int64(u64Of(a["reserved"])),
			CreatedAt:      a["created_at"].(string),
			FinishedAt:     optStrOf(a["finished_at"]),
		}
		if a["usage"] != nil {
			b, err := serdejson.MarshalSorted(a["usage"])
			if err != nil {
				t.Fatal(err)
			}
			s := string(b)
			att.UsageRaw = &s
		}
		if est, ok := asI64(a["estimated"]); ok {
			att.EstimatedMicro = &est
		}
		turn.Attempts = append(turn.Attempts, att)
	}
	return turn
}

func u64Of(v any) uint64 {
	n, _ := asU64(v)
	return n
}

func asI64(v any) (int64, bool) {
	n, ok := v.(json.Number)
	if !ok {
		return 0, false
	}
	i, err := strconv.ParseInt(string(n), 10, 64)
	return i, err == nil
}
