package cacheclock

import (
	"context"
	"os"
	"strconv"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/localfs"
)

func annotateRun(id, status string) map[string]any {
	return map[string]any{"id": id, "agent_status": status}
}

func TestAnnotateAddsBothFieldsForClaude(t *testing.T) {
	c := New(fakeWindows{}, testClock())
	run := annotateRun("r-annotate", "idle")
	c.Annotate(run, "claude", done("2026-10-04T11:00:00Z"), testNowTime)
	if run["last_api_at"] != "2026-10-04T11:00:00.000Z" {
		t.Fatalf("last_api_at = %v", run["last_api_at"])
	}
	if run["cache_ttl_secs"] != int64(3600) {
		t.Fatalf("cache_ttl_secs = %v", run["cache_ttl_secs"])
	}
	if run["keep_warm_skip"] != false || run["keep_warm_replied_at"] != nil || run["cache_kept_warm_at"] != nil {
		t.Fatalf("保溫欄位預設值錯：%v %v %v", run["keep_warm_skip"], run["keep_warm_replied_at"], run["cache_kept_warm_at"])
	}
	replied := "2026-10-04T11:30:00.000Z"
	t2 := &LastTurn{Status: "completed", CompletedAt: sp("2026-10-04T11:00:00Z"), KeepWarmSkip: true, KeepWarmRepliedAt: &replied}
	c.Annotate(run, "claude", t2, testNowTime)
	if run["keep_warm_skip"] != true || run["keep_warm_replied_at"] != replied {
		t.Fatalf("保溫欄位未更新：%v %v", run["keep_warm_skip"], run["keep_warm_replied_at"])
	}
}

func TestAnnotateNeverCarriesACountdownForGrok(t *testing.T) {
	c := New(fakeWindows{}, testClock())
	run := annotateRun("r-grok", "idle")
	c.Annotate(run, "grok", done(testNow), testNowTime)
	if run["last_api_at"] != nil || run["cache_ttl_secs"] != nil {
		t.Fatalf("grok 不該有倒數：%v %v", run["last_api_at"], run["cache_ttl_secs"])
	}
	c.Annotate(nil, "claude", done(testNow), testNowTime)
}

func TestAnnotateCodexCountsDownAnHourAndStopsAfterACompaction(t *testing.T) {
	c := New(fakeWindows{}, testClock())
	run := annotateRun("r-codex", "idle")
	c.Annotate(run, "codex", &LastTurn{Status: "completed", CompletedAt: sp("2026-10-04T11:00:00.000Z"), CompactedAt: sp("2026-10-04T11:30:00.000Z")}, testNowTime)
	if run["last_api_at"] != "2026-10-04T11:00:00.000Z" {
		t.Fatalf("codex 仍帶 last_api_at：%v", run["last_api_at"])
	}
	if run["cache_ttl_secs"] != int64(3600) || run["cache_compacted"] != true {
		t.Fatalf("codex 倒數 60 分，壓縮後算冷：%v %v", run["cache_ttl_secs"], run["cache_compacted"])
	}
}

func TestManualAndWarmCompactionStopTheCountdown(t *testing.T) {
	c := New(fakeWindows{}, testClock())
	last := &LastTurn{Status: "completed", CompletedAt: sp("2026-10-04T10:05:00.000Z"), CompactedAt: sp("2026-10-04T11:00:00.000Z")}
	run := annotateRun("r-compact", "idle")
	c.Annotate(run, "claude", last, testNowTime)
	if run["cache_compacted"] != true {
		t.Fatal("手動壓縮（11:00）晚於最後活動（10:05），倒數應停")
	}
	codex := annotateRun("r-compact-codex", "idle")
	c.Annotate(codex, "codex", last, testNowTime)
	if codex["cache_compacted"] != true {
		t.Fatal("codex 壓縮後 cache 也算沒了")
	}
	after := &LastTurn{Status: "completed", CompletedAt: sp("2026-10-04T11:12:00.000Z")}
	run = annotateRun("r-compact-after", "idle")
	c.Annotate(run, "claude", after, testNowTime)
	if run["cache_compacted"] != false {
		t.Fatal("壓縮後有新回合（compacted_at 為 nil）應恢復倒數")
	}
	busy := annotateRun("r-compact-busy", "working")
	c.Annotate(busy, "claude", &LastTurn{Status: "completed", CompletedAt: sp("2026-10-04T10:05:00.000Z"), CompactedAt: sp("2026-10-04T11:00:00.000Z")}, testNowTime)
	if busy["cache_compacted"] != false {
		t.Fatal("working 時不算 compacted")
	}
}

func TestSystemCompactionMovesTheClock(t *testing.T) {
	c := New(fakeWindows{}, testClock())
	last := &LastTurn{Status: "completed", CompletedAt: sp("2026-10-04T10:05:00.000Z"), SystemCompactedAt: sp("2026-10-04T11:00:00.000Z")}
	idle := annotateRun("r-sys-idle", "idle")
	c.Annotate(idle, "claude", last, testNowTime)
	if idle["cache_compacted"] != true {
		t.Fatal("閒置系統壓縮之後沒有呼叫就算冷")
	}
	if idle["last_api_at"] != "2026-10-04T11:00:00.000Z" {
		t.Fatalf("計時應從壓縮完成起算：%v", idle["last_api_at"])
	}
}

func TestInTurnAutoCompactionCountsFromTheTurnEnd(t *testing.T) {
	c := New(fakeWindows{}, testClock())
	last := &LastTurn{Status: "completed", CompletedAt: sp("2026-10-04T11:00:10.022Z"), SystemCompactedAt: sp("2026-10-04T11:00:10.000Z")}
	run := annotateRun("r-auto", "idle")
	c.Annotate(run, "claude", last, testNowTime)
	if run["cache_compacted"] != false {
		t.Fatal("系統壓縮不停倒數")
	}
	if run["last_api_at"] != "2026-10-04T11:00:10.022Z" {
		t.Fatalf("回合完成時間起算：%v", run["last_api_at"])
	}
}

func TestWorkingRunIsHotUnlessAKeepWarmWindowIsOpen(t *testing.T) {
	last := done("2026-10-04T10:00:00.000Z")

	cold := New(fakeWindows{}, testClock())
	hot := annotateRun("r-hot", "working")
	cold.Annotate(hot, "claude", last, testNowTime)
	if hot["last_api_at"] != testNow {
		t.Fatalf("working 且沒有保溫窗口：應為現在，got %v", hot["last_api_at"])
	}

	warm := New(fakeWindows{window: map[string]bool{"r-warm": true}}, testClock())
	run := annotateRun("r-warm", "working")
	warm.Annotate(run, "claude", last, testNowTime)
	if run["last_api_at"] != "2026-10-04T10:00:00.000Z" {
		t.Fatalf("保溫窗口內的 working 不算活動：got %v", run["last_api_at"])
	}
	if run["cache_compacted"] != false {
		t.Fatal("窗口覆寫後不應被當成 working 而停掉倒數")
	}
}

func TestAnnotateReadsTheStatuslineLedger(t *testing.T) {
	c := New(fakeWindows{}, testClock())
	c.OnAgyTranscript("r-agy", "2026-10-04T11:45:00.000Z")
	run := annotateRun("r-agy", "idle")
	c.Annotate(run, "agy", done("2026-10-04T11:00:00.000Z"), testNowTime)
	if run["last_api_at"] != "2026-10-04T11:45:00.000Z" {
		t.Fatalf("agy transcript 時間應參與取最晚：%v", run["last_api_at"])
	}
	if run["cache_ttl_secs"] != int64(3600) {
		t.Fatalf("agy 1 小時 TTL：%v", run["cache_ttl_secs"])
	}
}

func TestAnnotateReplacesAStaleFieldWhenNoTurnIsKnown(t *testing.T) {
	c := New(fakeWindows{}, testClock())
	run := annotateRun("r-none", "idle")
	run["last_api_at"] = "stale"
	c.Annotate(run, "claude", nil, testNowTime)
	if run["last_api_at"] != nil || run["cache_ttl_secs"] != int64(3600) || run["keep_warm_skip"] != false {
		t.Fatalf("無回合：last_api_at 應為 nil、TTL 仍由 kind 決定：%v %v", run["last_api_at"], run["cache_ttl_secs"])
	}
}

func TestAnnotateEndsWithThePromptCacheReadingOfACodexRun(t *testing.T) {
	c := New(fakeWindows{}, testClock())
	path := t.TempDir() + "/rollout-codex-annotate.jsonl"
	line := `{"timestamp":"2026-10-04T11:00:00.000Z","type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"input_tokens":9000,"cached_input_tokens":8000,"output_tokens":100},"last_token_usage":{"input_tokens":4000,"cached_input_tokens":3000,"output_tokens":50},"model_context_window":200000}}}` + "\n"
	if err := os.WriteFile(path, []byte(line), 0o600); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	c.PromptCache().RefreshLocal(ctx, localfs.New(), "r-codex-annotate-cc", "s-cc", func(context.Context) (string, bool) { return path, true })
	run := annotateRun("r-codex-annotate-cc", "idle")
	c.Annotate(run, "codex", nil, testNowTime)
	pc, ok := run["prompt_cache"].(map[string]any)
	if !ok || pc["source"] != "rollout_estimate" || pc["context_used_tokens"] != int64(4000) {
		t.Fatalf("prompt_cache = %v", run["prompt_cache"])
	}
	at := time.Date(2026, 10, 4, 11, 0, 0, 0, time.UTC)
	for m, warm := range map[int]bool{1: true, 59: true, 60: false, 90: false} {
		c.Annotate(run, "codex", nil, at.Add(time.Duration(m)*time.Minute))
		pc := run["prompt_cache"].(map[string]any)
		if pc["warm"] != warm || pc["ttl_secs"] != int64(3600) || pc["expires_at"] != at.Add(time.Hour).Unix() {
			t.Fatalf("%d min: %v", m, pc)
		}
	}
}

func TestIdleAutoCompactionMakesAStatuslineCacheCold(t *testing.T) {
	c := New(fakeWindows{}, testClock())
	last := &LastTurn{Status: "completed", CompletedAt: sp("2026-10-04T10:05:00.000Z"), SystemCompactedAt: sp("2026-10-04T11:00:00.000Z")}
	run := annotateRun("r-sys-statusline", "idle")
	run["status_json"] = `{"prompt_cache":{"warm":true,"expires_at":1790000000,"ttl":"1h"}}`
	c.Annotate(run, "claude", last, testNowTime)
	pc, ok := run["prompt_cache"].(map[string]any)
	if !ok || pc["warm"] != false {
		t.Fatalf("閒置自動壓縮、沒有後續呼叫：statusLine 熱也算冷：%v", run["prompt_cache"])
	}
	working := annotateRun("r-sys-working", "working")
	working["status_json"] = `{"prompt_cache":{"warm":true,"expires_at":1790000000,"ttl":"1h"}}`
	c.Annotate(working, "claude", last, testNowTime)
	if pc, _ := working["prompt_cache"].(map[string]any); pc["warm"] != true {
		t.Fatalf("回合進行中不算冷：%v", working["prompt_cache"])
	}
}

func TestAutoCompactedWithoutLaterCall(t *testing.T) {
	cases := []struct {
		name string
		last *LastTurn
		want bool
	}{
		{"nil", nil, false},
		{"never compacted", &LastTurn{Status: "completed", CompletedAt: sp("2026-10-04T10:05:00.000Z")}, false},
		{"compaction after the last turn", &LastTurn{Status: "completed", CompletedAt: sp("2026-10-04T10:05:00.000Z"), SystemCompactedAt: sp("2026-10-04T11:00:00.000Z")}, true},
		{"turn finished after the compaction", &LastTurn{Status: "completed", CompletedAt: sp("2026-10-04T11:00:10.022Z"), SystemCompactedAt: sp("2026-10-04T11:00:10.000Z")}, false},
		{"turn closed in the same millisecond as the compaction note", &LastTurn{Status: "completed", CompletedAt: sp("2026-10-04T11:00:00.000Z"), SystemCompactedAt: sp("2026-10-04T11:00:00.000Z")}, true},
		{"turn finished 1 ms after the compaction note", &LastTurn{Status: "completed", CompletedAt: sp("2026-10-04T11:00:00.001Z"), SystemCompactedAt: sp("2026-10-04T11:00:00.000Z")}, false},
		{"keep-warm call after the compaction", &LastTurn{Status: "completed", CompletedAt: sp("2026-10-04T10:05:00.000Z"), KeptWarmAt: sp("2026-10-04T11:10:00.000Z"), SystemCompactedAt: sp("2026-10-04T11:00:00.000Z")}, false},
		{"turn still in flight", &LastTurn{Status: "in_flight", SystemCompactedAt: sp("2026-10-04T11:00:00.000Z")}, false},
	}
	for _, c := range cases {
		if got := AutoCompactedWithoutLaterCall(c.last); got != c.want {
			t.Errorf("%s: %v, want %v", c.name, got, c.want)
		}
	}
}

func TestCompactionGivesOneColdVerdict(t *testing.T) {
	compacted := "2026-10-04T11:00:00.000Z"
	before, after := "2026-10-04T10:05:00.000Z", "2026-10-04T11:10:00.000Z"
	status := `{"prompt_cache":{"warm":true,"ttl":"1h","expires_at":` + strconv.FormatInt(testNowTime.Unix()+600, 10) + `}}`
	kinds := map[string]func(l *LastTurn){
		"manual": func(l *LastTurn) { l.CompactedAt, l.CompactCommand = &compacted, true },
		"warm":   func(l *LastTurn) { l.CompactedAt = &compacted },
		"system": func(l *LastTurn) { l.SystemCompactedAt = &compacted },
	}
	cases := []struct {
		name, agent, completed string
		cold                   bool
	}{
		{"no later call", "idle", before, true},
		{"later call", "idle", after, false},
		{"working", "working", before, false},
		{"working after a later call", "working", after, false},
	}
	for kind, compact := range kinds {
		for _, tc := range cases {
			last := &LastTurn{Status: "completed", CompletedAt: sp(tc.completed)}
			compact(last)
			run := annotateRun("r-"+kind, tc.agent)
			run["status_json"] = status
			New(fakeWindows{}, testClock()).Annotate(run, "claude", last, testNowTime)
			pc, ok := run["prompt_cache"].(map[string]any)
			if !ok {
				t.Fatal(kind, tc.name, "no prompt_cache")
			}
			if run["cache_compacted"] != tc.cold || pc["warm"] != !tc.cold {
				t.Errorf("%s, %s: cache_compacted=%v warm=%v", kind, tc.name, run["cache_compacted"], pc["warm"])
			}
		}
	}
}
