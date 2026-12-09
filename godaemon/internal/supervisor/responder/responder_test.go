package responder

import (
	"strings"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisor/store"
)

func TestValidModelAcceptsOnlyCLIAliasShapes(t *testing.T) {
	for _, m := range []string{"opus", "sonnet-4.5", "gpt_5", "1x", strings.Repeat("a", 40)} {
		if !ValidModel(m) {
			t.Errorf("%q should be valid", m)
		}
	}
	for _, m := range []string{"", "--flag", " opus", "Opus", ".x", "a b", "a;rm", strings.Repeat("a", 41)} {
		if ValidModel(m) {
			t.Errorf("%q should be refused", m)
		}
	}
}

func TestBatchDueWaitsForTheWholeBatchAndNeverGetsStuckOnBadTimes(t *testing.T) {
	now := time.Date(2026, 9, 13, 15, 0, 30, 0, time.UTC)
	ptr := func(s string) *string { return &s }
	if BatchDue("2026-09-13T15:00:20Z", nil, 15, now) {
		t.Error("10 秒前才進來：等同一陣的其他申請")
	}
	if !BatchDue("2026-09-13T15:00:15Z", nil, 15, now) {
		t.Error("滿 15 秒就喚醒")
	}
	if BatchDue("2026-09-13T15:00:00Z", ptr("2026-09-13T15:00:20Z"), 15, now) {
		t.Error("上一次喚醒才 10 秒前")
	}
	if !BatchDue("2026-09-13T15:00:00Z", ptr("2026-09-13T15:00:10Z"), 15, now) {
		t.Error("上一次喚醒已滿 20 秒")
	}
	if !BatchDue("garbage", ptr("2099-01-01T00:00:00Z"), 15, now) {
		t.Error("壞時間與往回跳的時鐘不能卡住事件")
	}
}

func TestBackoffGrowsThenCapsAndNeverDropsBelowFifteen(t *testing.T) {
	var got []uint64
	for _, a := range []int64{0, 1, 2, 3, 4, 5, 40} {
		got = append(got, BackoffSecs(a, 300))
	}
	want := []uint64{15, 30, 60, 120, 240, 300, 300}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("backoff = %v, want %v", got, want)
		}
	}
	if BackoffSecs(3, 0) != 15 {
		t.Error("上限設成 0 也至少等 15 秒，不會變成每 tick 狂送")
	}
}

func TestQuotaRetryPicksTheResetOnlyWhenItIsEarlierAndStillAhead(t *testing.T) {
	retry := "2099-01-01T00:10:00.000Z"
	future := "2099-01-01T00:05:00Z"
	past := "2000-01-01T00:00:00Z"
	if got := QuotaRetryAt(&future, retry); got != future {
		t.Errorf("reset 較早而且還沒到：%q", got)
	}
	if got := QuotaRetryAt(&past, retry); got != retry {
		t.Errorf("reset 已過：照退避 %q", got)
	}
	later := "2099-01-01T01:00:00Z"
	if got := QuotaRetryAt(&later, retry); got != retry {
		t.Errorf("reset 比退避晚：照退避 %q", got)
	}
	if got := QuotaRetryAt(nil, retry); got != retry {
		t.Errorf("沒有 reset：%q", got)
	}
}

func TestSnippetCountsCharactersAndMarksTheCut(t *testing.T) {
	if Snippet("  \n ", 5) != "（空）" {
		t.Error("空白要寫成（空）")
	}
	if Snippet("abc", 3) != "abc" {
		t.Error("剛好夠長不加省略號")
	}
	if Snippet("abcdef", 3) != "abc…" {
		t.Errorf("got %q", Snippet("abcdef", 3))
	}
	if Snippet("申請重建協調", 4) != "申請重建…" {
		t.Errorf("按字元數切，不切壞 UTF-8：%q", Snippet("申請重建協調", 4))
	}
}

func TestPersonaBodyDropsTheFrontmatter(t *testing.T) {
	if got := PersonaBody("---\nname: x\n---\n\n  你是協調者  \n"); got != "你是協調者" {
		t.Errorf("got %q", got)
	}
	if got := PersonaBody("  無分隔  "); got != "無分隔" {
		t.Errorf("got %q", got)
	}
}

func TestRuntimeJSONNamesTheResponderAndItsManager(t *testing.T) {
	mgr := "patrol"
	v := RuntimeJSON(7788, "resp", &mgr, "/data")
	checks := map[string]any{
		"daemon_url":       "http://127.0.0.1:7788",
		"role":             "responder",
		"self_bot_id":      "resp",
		"responder_bot_id": "resp",
		"manager_bot_id":   "patrol",
		"data_dir":         "/data",
		"supervisor_id":    store.SupervisorID,
	}
	for k, want := range checks {
		if v[k] != want {
			t.Errorf("%s = %v, want %v", k, v[k], want)
		}
	}
	if RuntimeJSON(1, "resp", nil, "")["manager_bot_id"] != nil {
		t.Error("沒有巡檢時 manager_bot_id 是 null")
	}
}
