package statusline

import (
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/serdejson"
)

func value(t *testing.T, raw string) any {
	t.Helper()
	v, err := serdejson.DecodeAny(raw)
	if err != nil {
		t.Fatalf("%s: %v", raw, err)
	}
	return v
}

func want(t *testing.T, raw string, expect string, path ...string) {
	t.Helper()
	got, err := serdejson.MarshalSortedString(at(value(t, raw), path...))
	if err != nil || got != expect {
		t.Fatalf("%v = %s (%v), want %s\n%s", path, got, err, expect, raw)
	}
}

func TestAgyStatusJSONPercentageUsesTheConfiguredWindowAndCapsAt100(t *testing.T) {
	for _, c := range []struct {
		tokens int64
		window uint64
		pct    string
	}{{20_000, 1_048_576, "1.9"}, {20_000, 400_000, "5.0"}, {20_000, 1_000_000, "2.0"}, {1, 3, "33.3"}, {500_000, 400_000, "100.0"}, {400_000, 400_000, "100.0"}, {0, 400_000, "0.0"}} {
		raw, ok := StatusJSON(nil, &c.tokens, c.window)
		if !ok {
			t.Fatal("no status")
		}
		want(t, raw, c.pct, "context_window", "used_percentage")
	}
	if _, ok := StatusJSON(nil, nil, 1); ok {
		t.Fatal("nothing to report")
	}
}

const officialPayload = `{"hookEventName":"state","conversation_id":"conv-official-1",
"transcript_path":"/home/u/.gemini/antigravity/brain/conv-official-1/.system_generated/logs/transcript.jsonl",
"model":{"id":"gemini-4-argon","display_name":"Gemini 4 Argon (Medium)","effort":"medium"},
"context_window":{"total_input_tokens":143600,"total_output_tokens":4200,"context_window_size":1048576,"used_percentage":13.7,"remaining_percentage":86.3,
"current_usage":{"input_tokens":3415,"output_tokens":512,"cache_creation_input_tokens":0,"cache_read_input_tokens":140185}},
"agent_state":"working","tool_confirmation_pending":true,"task_count":2,"pending_input_count":1,"quota":{"gemini":{"remaining_fraction":0.82}}}`

func TestOfficialStatuslinePayloadPopulatesContextModelStateAndDropsTranscriptPath(t *testing.T) {
	payload := value(t, officialPayload)
	for _, c := range []struct{ payload, slug string }{
		{officialPayload, "gemini-4-argon-medium"},
		{`{"model":{"id":"gemini-pro-orchestrator-g1-pro","display_name":"Orchestrator (Argon)","effort":"xhigh"}}`, "gemini-pro-orchestrator-g1-pro"},
		{`{"model":{"id":"gemini-pro-orchestrator-neon","effort":"xhigh"}}`, "gemini-pro-orchestrator-neon"},
		{`{"model":{"id":"Gemini 3.8 Flash (High)","effort":"high"}}`, "gemini-3.8-flash-high"},
		{`{"model":{"id":"Orchestrator (Argon)"}}`, "gemini-pro-orchestrator-g1-pro"},
		{`{"model":{"id":"Orchestrator (Neon)"}}`, "gemini-pro-orchestrator-neon"},
	} {
		if got, ok := ModelSlugFromStatusline(value(t, c.payload)); !ok || got != c.slug {
			t.Fatalf("%s -> %q %v, want %q", c.payload, got, ok, c.slug)
		}
	}
	fallback := "gemini-3.8-flash-medium"
	raw, ok := StatusJSONFromStatusline(payload, nil, &fallback, 400_000)
	if !ok || !HasStatusline(&raw) {
		t.Fatalf("status = %q %v", raw, ok)
	}
	for expect, path := range map[string]string{
		`"gemini-4-argon-medium"`:   "model.id",
		`"Gemini 4 Argon (Medium)"`: "model.display_name",
		`"medium"`:                  "model.effort",
		`{"level":"medium"}`:        "effort",
		`1048576`:                   "context_window.context_window_size",
		`143600`:                    "context_window.total_input_tokens",
		`4200`:                      "context_window.total_output_tokens",
		`13.7`:                      "context_window.used_percentage",
		`86.3`:                      "context_window.remaining_percentage",
		`3415`:                      "context_window.current_usage.input_tokens",
		`140185`:                    "context_window.current_usage.cache_read_input_tokens",
		`"working"`:                 "agent_state",
		`true`:                      "tool_confirmation_pending",
		`2`:                         "task_count",
		`1`:                         "pending_input_count",
		`0.82`:                      "quota.gemini.remaining_fraction",
	} {
		want(t, raw, expect, strings.Split(path, ".")...)
	}
	if strings.Contains(raw, "transcript") {
		t.Fatal(raw)
	}
}

func TestARedrawWithoutAReadingKeepsThePreviousContextModelAndQuota(t *testing.T) {
	prev := `{"context_window":{"total_input_tokens":5,"context_window_size":10,"used_percentage":50.0},"model":{"id":"m","display_name":"M","effort":"low"},"quota":{"a":1}}`
	raw, ok := StatusJSONFromStatusline(value(t, `{"context_window":{"total_input_tokens":0},"agent_state":"idle"}`), &prev, nil, 100)
	if !ok {
		t.Fatal("no status")
	}
	want(t, raw, `{"context_window_size":10,"total_input_tokens":5,"used_percentage":50.0}`, "context_window")
	want(t, raw, `{"display_name":"M","effort":"low","id":"m"}`, "model")
	want(t, raw, `{"a":1}`, "quota")
	want(t, raw, `false`, "tool_confirmation_pending")
}

func TestTheCompactionLineGivesBeforeAndAfterInTokens(t *testing.T) {
	for screen, expect := range map[string][2]int64{
		"440 steps summarized · context 404.9k → ~23.0k (3.3k summary)":                     {404_900, 23_000},
		"Conversation compacted\n12 steps summarized · context 19.7k → ~22.5k (1k summary)": {19_700, 22_500},
		"context 1.2M → ~80k": {1_200_000, 80_000},
	} {
		before, after, ok := ParseCompactionLine(screen)
		if !ok || before != expect[0] || after != expect[1] {
			t.Fatalf("%q -> %d %d %v", screen, before, after, ok)
		}
	}
}

func TestAMalformedOrMissingCompactionLineChangesNothing(t *testing.T) {
	for _, screen := range []string{"context 404.9k → 23.0k", "context abc → ~1k", "context 404.9x → ~23k", "plain screen with no compaction"} {
		if _, _, ok := ParseCompactionLine(screen); ok {
			t.Fatalf("%q parsed", screen)
		}
	}
}

func TestACompactionSetsTheReadingOnceAndRemembersTheStaleOne(t *testing.T) {
	c := NewCompactions()
	before := `{"_agm_statusline":true,"context_window":{"total_input_tokens":403489,"context_window_size":1048576,"used_percentage":38.5},"model":{"id":"gemini-3.8-flash-medium"}}`
	screen := "Conversation compacted\n440 steps summarized · context 404.9k → ~23.0k (3.3k summary)"
	next, ok := c.Update("r", &before, screen, 1_048_576)
	if !ok {
		t.Fatal("compaction applies")
	}
	want(t, next, "23000", "context_window", "total_input_tokens")
	want(t, next, "1048576", "context_window", "context_window_size")
	want(t, next, `"gemini-3.8-flash-medium"`, "model", "id")
	if n, ok := c.PreCompactTokens("r"); !ok || n != 404_900 {
		t.Fatalf("pre compact = %d %v", n, ok)
	}
	if _, ok := c.Update("r", &next, screen, 1_048_576); ok {
		t.Fatal("the same line is not applied twice")
	}
	c.ForgetPreCompact("r")
	if _, ok := c.PreCompactTokens("r"); ok {
		t.Fatal("forgotten")
	}
}

func TestAStaleStatuslineReadingIsHeldUntilTheNumberChanges(t *testing.T) {
	prev := `{"context_window":{"total_input_tokens":23000,"context_window_size":1048576,"used_percentage":2.2}}`
	held, ok := StaleHeldContext(`{"_agm_statusline":true,"context_window":{"total_input_tokens":403489}}`, &prev, 404_900)
	if ok {
		t.Fatalf("below the pre-compact size is not stale: %s", held)
	}
	held, ok = StaleHeldContext(`{"_agm_statusline":true,"context_window":{"total_input_tokens":404900}}`, &prev, 404_900)
	if !ok {
		t.Fatal("stale reading is held")
	}
	want(t, held, "23000", "context_window", "total_input_tokens")
}

func TestWaitingSubagentMarksConfirmationPendingAndIsKept(t *testing.T) {
	payload := value(t, `{"agent_state":"working","tool_confirmation_pending":false,"subagents":[{"id":"s1","status":"running"},{"id":"s2","status":"waiting"}]}`)
	if !HasWaitingSubagent(at(payload, "subagents")) {
		t.Fatal("waiting subagent not detected")
	}
	raw, ok := StatusJSONFromStatusline(payload, nil, nil, 400_000)
	if !ok {
		t.Fatal("no status")
	}
	want(t, raw, `true`, "tool_confirmation_pending")
	want(t, raw, `[{"id":"s1","status":"running"},{"id":"s2","status":"waiting"}]`, "subagents")
	for rawSub, expect := range map[string]bool{
		`[{"status":"running"}]`: false,
		`[{"status":"WAITING"}]`: true,
		`[{"status":" done "}]`:  false,
		`[]`:                     false,
		`"waiting"`:              false,
		`[{"name":"x"}]`:         false,
	} {
		if got := HasWaitingSubagent(value(t, rawSub)); got != expect {
			t.Fatalf("%s = %v, want %v", rawSub, got, expect)
		}
	}
	raw, ok = StatusJSONFromStatusline(value(t, `{"agent_state":"idle","subagents":[{"status":"running"}]}`), nil, nil, 400_000)
	if !ok {
		t.Fatal("no status")
	}
	want(t, raw, `false`, "tool_confirmation_pending")
}

func TestCompactionsRetainRunsAndUnapply(t *testing.T) {
	c := NewCompactions()
	seed := `{"context_window":{"context_window_size":1000000,"used_percentage":40}}`
	screen := "12 steps summarized · context 404.9k → ~23.0k (3.3k summary)\n"
	if _, ok := c.Update("bad", nil, screen, 0); ok {
		t.Fatal("missing status and fallback must not apply")
	}
	if _, ok := c.Update("bad", &seed, screen, 1_048_576); !ok {
		t.Fatal("failed compaction must not prevent later apply")
	}
	c.Unapply("bad")
	if _, ok := c.PreCompactTokens("bad"); ok {
		t.Fatal("Unapply must clear pre-compact tokens")
	}
	for _, id := range []string{"keep", "gone"} {
		if _, ok := c.Update(id, &seed, screen, 1_048_576); !ok {
			t.Fatalf("compaction must apply for %s", id)
		}
	}
	c.RetainRuns([]string{"keep"})
	if _, ok := c.PreCompactTokens("gone"); ok {
		t.Fatal("RetainRuns must prune before for ended run")
	}
	if _, ok := c.PreCompactTokens("keep"); !ok {
		t.Fatal("RetainRuns must keep active run")
	}
	if _, ok := c.Update("gone", &seed, screen, 1_048_576); !ok {
		t.Fatal("RetainRuns must prune applied for ended run")
	}
	if _, ok := c.Update("keep", &seed, screen, 1_048_576); ok {
		t.Fatal("RetainRuns must keep applied for active run")
	}
}

func TestAgyStatuslineKeepsModelQuotaBucketOnlyWhenPresent(t *testing.T) {
	with := value(t, `{"model":{"id":"gemini-4-argon","display_name":"Gemini 4 Argon","quota_bucket":" gemini_weekly "},"quota":{"gemini_weekly":{"remaining_fraction":0.5}}}`)
	raw, ok := StatusJSONFromStatusline(with, nil, nil, 0)
	if !ok {
		t.Fatal("no status")
	}
	want(t, raw, `"gemini_weekly"`, "model", "quota_bucket")
	without := value(t, `{"model":{"id":"gemini-4-argon","display_name":"Gemini 4 Argon"}}`)
	raw, ok = StatusJSONFromStatusline(without, nil, nil, 0)
	if !ok {
		t.Fatal("no status")
	}
	if strings.Contains(raw, "quota_bucket") {
		t.Fatalf("a missing bucket must stay missing: %s", raw)
	}
}

const realShapeQuotaPayload = `{"hookEventName":"state","conversation_id":"conv-anon","version":"1.6.4",
"model":{"id":"gemini-helium-medium","display_name":"Gemini Helium (Medium)","effort":"medium"},
"context_window":{"context_window_size":1048576,"used_percentage":2.5,"remaining_percentage":97.5,"total_input_tokens":26000,"total_output_tokens":900},
"agent_state":"idle","task_count":0,"pending_input_count":0,
"quota":{"3p-5h":{"disabled":true,"remaining_fraction":1,"reset_in_seconds":0,"reset_time":"2026-01-01T00:00:00Z"},
"3p-weekly":{"remaining_fraction":0.9,"reset_in_seconds":1000,"reset_time":"2026-01-02T00:00:00Z"},
"gemini-5h":{"remaining_fraction":0.6,"reset_in_seconds":2000,"reset_time":"2026-01-01T02:00:00Z"},
"gemini-weekly":{"remaining_fraction":0.8,"reset_in_seconds":3000,"reset_time":"2026-01-03T00:00:00Z"}}}`

func TestRealStatuslineQuotaKeysPassThroughUnchanged(t *testing.T) {
	raw, ok := StatusJSONFromStatusline(value(t, realShapeQuotaPayload), nil, nil, 0)
	if !ok {
		t.Fatal("no status")
	}
	want(t, raw, `0.6`, "quota", "gemini-5h", "remaining_fraction")
	want(t, raw, `true`, "quota", "3p-5h", "disabled")
	want(t, raw, `"gemini-helium-medium"`, "model", "id")
	if strings.Contains(raw, "quota_bucket") {
		t.Fatalf("no quota_bucket in the real shape: %s", raw)
	}
}
