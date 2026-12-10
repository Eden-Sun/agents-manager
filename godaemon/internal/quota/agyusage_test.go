package quota

import (
	"encoding/json"
	"math"
	"testing"
)

const agyReal = `{"conversation_id":"","status":"SUCCESS","command":{"data":{"groups":[
{"name":"Gemini Models","buckets":[{"id":"gemini-weekly","window":"weekly","remaining_fraction":0.98,"reset_time":"2026-10-11T15:39:29Z"},{"id":"gemini-5h","name":"Five Hour Limit Remaining","window":"five_hour","remaining_fraction":0.23,"reset_time":"2026-10-05T15:00:00Z"}]},
{"name":"Claude and GPT models","buckets":[{"id":"claude-gpt-weekly","window":"weekly","remaining_fraction":1.0,"reset_time":"2026-10-11T15:56:55Z"},{"id":"claude-gpt-5h","name":"Five Hour Limit Remaining","window":"five_hour","remaining_fraction":0.67,"reset_time":"2026-10-05T15:30:00Z"}]}]}}}`

func near(a, b float64) bool { return math.Abs(a-b) < 1e-9 }

func reset(w *Window) string {
	if w == nil || w.ResetsAt == nil {
		return ""
	}
	return *w.ResetsAt
}

func mustAgy(t *testing.T, s string) Quota {
	t.Helper()
	q, ok := ParseAgyUsage(s)
	if !ok {
		t.Fatalf("not parsed: %s", s)
	}
	return q
}

func TestTheRealAgyOutputKeepsBothGeminiWindowsAndTheClaudeGPTPoolApart(t *testing.T) {
	g := mustAgy(t, agyReal)
	if !near(g.SevenDay.UsedPct, 2) || reset(g.SevenDay) != "2026-10-11T15:39:29.000Z" || !near(g.FiveHour.UsedPct, 77) || reset(g.FiveHour) != "2026-10-05T15:00:00.000Z" {
		t.Fatalf("%+v %+v", g.SevenDay, g.FiveHour)
	}
	if g.Fable != nil || g.Source != "agy-usage" || !near(g.ClaudeGPTFiveHour.UsedPct, 33) || reset(g.ClaudeGPTFiveHour) != "2026-10-05T15:30:00.000Z" || !near(g.ClaudeGPTWeekly.UsedPct, 0) || reset(g.ClaudeGPTWeekly) != "2026-10-11T15:56:55.000Z" {
		t.Fatalf("%+v", g)
	}
}

func TestAnUnopenedClaudeGPTWindowHasNoResetTime(t *testing.T) {
	g := mustAgy(t, `{"command":{"data":{"groups":[{"name":"Claude and GPT models","buckets":[{"id":"claude-gpt-5h","name":"Five Hour Limit Remaining","window":"five_hour","remaining_fraction":1.0,"reset_time":"1970-01-01T00:00:00Z"},{"id":"claude-gpt-weekly","window":"weekly","remaining_fraction":1.0,"reset_time":"2026-12-10T17:17:58Z"}]}]}}}`)
	if g.ClaudeGPTFiveHour == nil || g.ClaudeGPTFiveHour.ResetsAt != nil || reset(g.ClaudeGPTWeekly) != "2026-12-10T17:17:58.000Z" {
		t.Fatalf("%+v", g)
	}
	raw, _ := json.Marshal(g)
	var m map[string]any
	_ = json.Unmarshal(raw, &m)
	if _, ok := m["claude_gpt_five_hour"]; !ok {
		t.Fatal(string(raw))
	}
	if _, ok := m["argon_weekly"]; ok {
		t.Fatal(string(raw))
	}
}

func TestLegacyAgyTabRowsFillTheGeminiWeekAndTheClaudeGPTWeek(t *testing.T) {
	g := mustAgy(t, `{"response":"Gemini Models\tWeekly Limit Remaining\t97%\t2026-12-12T23:43:15Z\nClaude and GPT models\tWeekly Limit Remaining\t100%\t2026-12-10T17:17:58Z\n"}`)
	if !near(g.SevenDay.UsedPct, 3) || !near(g.ClaudeGPTWeekly.UsedPct, 0) || g.ClaudeGPTFiveHour != nil || g.FiveHour != nil {
		t.Fatalf("%+v", g)
	}
}

func TestArgonWeeklyIsKeptApartAndNeverOverwritesGeminiWeekly(t *testing.T) {
	g := mustAgy(t, `{"command":{"data":{"groups":[
{"name":"Gemini Models","buckets":[{"id":"gemini-weekly","window":"weekly","remaining_fraction":0.85,"reset_time":"2026-11-27T08:11:25Z"},{"id":"gemini-5h","name":"Five Hour Limit Remaining","window":"five_hour","remaining_fraction":0.5,"reset_time":"2026-11-21T10:00:00Z"}]},
{"name":"Claude and GPT models","buckets":[{"id":"3p-weekly","window":"weekly","remaining_fraction":0.9,"reset_time":"2026-11-27T08:00:00Z"},{"id":"3p-5h","window":"five_hour","remaining_fraction":0.7,"reset_time":"2026-11-21T10:00:00Z"}]},
{"name":"Gemini 4 Argon","buckets":[{"id":"gemini-argon-wtu-weekly","window":"weekly","remaining_fraction":0.875,"reset_time":"2026-11-27T08:02:23Z"}]}]}}}`)
	if !near(g.SevenDay.UsedPct, 15) || reset(g.SevenDay) != "2026-11-27T08:11:25.000Z" || !near(g.FiveHour.UsedPct, 50) {
		t.Fatalf("%+v", g)
	}
	if g.ArgonWeekly == nil || !near(g.ArgonWeekly.UsedPct, 12.5) || reset(g.ArgonWeekly) != "2026-11-27T08:02:23.000Z" || g.Fable != nil {
		t.Fatalf("%+v", g.ArgonWeekly)
	}
}

func TestNoArgonGroupMeansNoArgonKeyAndAnArgonFiveHourBucketIsIgnored(t *testing.T) {
	g := mustAgy(t, `{"command":{"data":{"groups":[{"name":"Gemini Models","buckets":[{"id":"gemini-weekly","window":"weekly","remaining_fraction":0.5}]}]}}}`)
	if g.ArgonWeekly != nil {
		t.Fatal("argon")
	}
	if _, ok := ParseAgyUsage(`{"command":{"data":{"groups":[{"name":"Gemini 4 Argon","buckets":[{"id":"gemini-argon-5h","window":"five_hour","remaining_fraction":0.5}]}]}}}`); ok {
		t.Fatal("Argon 沒有 5 小時限制")
	}
}

func TestThePlainTextAgyTableReadsAllFourRowsAndEpochZeroIsNone(t *testing.T) {
	text := "Gemini Models          Weekly Limit Remaining     97%   2026-12-12 23:43 UTC\n" +
		"Gemini Models          Five Hour Limit Remaining  94%   2026-12-06 04:43 UTC\n" +
		"Claude and GPT models  Weekly Limit Remaining    100%   2026-12-10 17:17 UTC\n" +
		"Claude and GPT models  Five Hour Limit Remaining 100%   1970-01-01 00:00 UTC\n"
	g := mustAgy(t, text)
	if !near(g.SevenDay.UsedPct, 3) || reset(g.SevenDay) != "2026-12-12T23:43:00.000Z" || !near(g.FiveHour.UsedPct, 6) || reset(g.FiveHour) != "2026-12-06T04:43:00.000Z" {
		t.Fatalf("%+v %+v", g.SevenDay, g.FiveHour)
	}
	if !near(g.ClaudeGPTWeekly.UsedPct, 0) || reset(g.ClaudeGPTWeekly) != "2026-12-10T17:17:00.000Z" || g.ClaudeGPTFiveHour == nil || g.ClaudeGPTFiveHour.ResetsAt != nil {
		t.Fatalf("%+v %+v", g.ClaudeGPTWeekly, g.ClaudeGPTFiveHour)
	}
}

func TestEpochZeroInEveryAgyTextSpellingIsNoneAndASecondsFormIsRead(t *testing.T) {
	g := mustAgy(t, "Claude and GPT models  Weekly Limit Remaining 40%   2026-12-10 17:17:58 UTC\nClaude and GPT models  Five Hour Limit Remaining 60%   1970-01-01 00:00:00 UTC\n")
	if reset(g.ClaudeGPTWeekly) != "2026-12-10T17:17:58.000Z" || g.ClaudeGPTFiveHour.ResetsAt != nil {
		t.Fatalf("%+v", g)
	}
	if g := mustAgy(t, `{"response":"Gemini Models\tFive Hour Limit Remaining\t50%\t1970-01-01T00:00:00Z\n"}`); g.FiveHour.ResetsAt != nil {
		t.Fatal("tab epoch")
	}
	if g := mustAgy(t, `{"command":{"data":{"groups":[{"name":"Claude and GPT models","buckets":[{"id":"claude-gpt-5h","window":"five_hour","remaining_fraction":1.0,"reset_time":"1970-01-01 00:00 UTC"}]}]}}}`); g.ClaudeGPTFiveHour.ResetsAt != nil {
		t.Fatal("json text epoch")
	}
	bad := mustAgy(t, "Claude and GPT models  Weekly Limit Remaining 40%   2026-13-45 99:99 UTC\n")
	if bad.ClaudeGPTWeekly.ResetsAt != nil || !near(bad.ClaudeGPTWeekly.UsedPct, 60) {
		t.Fatalf("%+v", bad.ClaudeGPTWeekly)
	}
}

func TestTheLegacyAgyResponseFormatStillPopulatesItsWeeklyWindow(t *testing.T) {
	g := mustAgy(t, `{"response":"Gemini Models\tWeekly Limit Remaining\t98%\t2026-10-11T15:39:29Z\nClaude and GPT models\tWeekly Limit Remaining\t100%\t2026-10-11T15:56:55Z\n"}`)
	if g.SevenDay.UsedPct != 2 || g.FiveHour != nil {
		t.Fatalf("%+v", g)
	}
}

func TestAnAgyFormatChangeIsNoneNeverAMadeUpNumber(t *testing.T) {
	for _, bad := range []string{
		"",
		"not json",
		`{"response": 5}`,
		`{"status":"SUCCESS"}`,
		`{"response": "nothing useful here\n"}`,
		`{"response": "Gemini Models\tWeekly Limit Remaining\tunknown\t2026-10-11T15:39:29Z"}`,
		`{"response": "Gemini Models\tDaily Limit Remaining\t90%\t2026-10-11T15:39:29Z"}`,
		`{"command":{"data":{"groups":[{"name":"Gemini Models","buckets":[{"id":"gemini-5h","window":"five_hour","remaining_fraction":1.4}]}]}}}`,
		`{"command":{"data":{"groups":[{"name":"Claude and GPT models","buckets":[{"id":"claude-gpt-monthly","window":"monthly","remaining_fraction":0.5}]}]}}}`,
		`{"response": "Some Other Models\tWeekly Limit Remaining\t90%\t2026-10-11T15:39:29Z"}`,
		"5",
		`{"response": "Gemini Models\tWeekly Limit Remaining\t0x1p-2%\t2026-10-11T15:39:29Z"}`,
	} {
		if _, ok := ParseAgyUsage(bad); ok {
			t.Errorf("%q", bad)
		}
	}
}

func TestExtraColumnsAMissingResetAndOutOfRangePercentagesAreTolerated(t *testing.T) {
	g := mustAgy(t, `{"response":"Gemini Models\tWeekly Limit Remaining\t120%\nClaude and GPT models\tWeekly Limit Remaining\t40%\tnote\t2026-10-11T00:00:00+00:00\n"}`)
	if g.SevenDay.UsedPct != 0 || g.SevenDay.ResetsAt != nil {
		t.Fatalf("%+v", g.SevenDay)
	}
	if reset(g.ClaudeGPTWeekly) != "2026-10-11T00:00:00.000Z" {
		t.Fatalf("%+v", g.ClaudeGPTWeekly)
	}
}
