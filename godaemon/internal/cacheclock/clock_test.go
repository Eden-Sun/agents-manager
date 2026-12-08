package cacheclock

import (
	"testing"
	"time"
)

const testNow = "2026-10-04T12:00:00.000Z"

var testNowTime = time.Date(2026, 10, 4, 12, 0, 0, 0, time.UTC)

func sp(s string) *string { return &s }

func ip(v int64) *int64 { return &v }

func done(at string) *LastTurn {
	return &LastTurn{Status: "completed", CompletedAt: sp(at)}
}

func TestTTLIsAnHourForClaudeAndAgyAndNoneForCodexAndGrok(t *testing.T) {
	if v, ok := TTLSecs("claude"); !ok || v != 3600 {
		t.Fatalf("claude ttl = %d,%v", v, ok)
	}
	if v, ok := TTLSecs("agy"); !ok || v != 3600 {
		t.Fatalf("agy ttl = %d,%v", v, ok)
	}
	if _, ok := TTLSecs("codex"); ok {
		t.Fatal("codex 的 cache 不會因閒置冷掉，不該有 TTL")
	}
	if !NeverCools("codex") || NeverCools("claude") || NeverCools("grok") {
		t.Fatal("never_cools 只有 codex")
	}
	if _, ok := TTLSecs("grok"); ok {
		t.Fatal("grok 不該有 TTL")
	}
}

func TestClaudeAPIHasPerBotTTLAndTracksActivity(t *testing.T) {
	check := func(name string, kind string, api *int64, wantV int64, wantOK bool) {
		t.Helper()
		v, ok := TTLSecsFor(kind, api)
		if v != wantV || ok != wantOK {
			t.Fatalf("%s: got (%d,%v) want (%d,%v)", name, v, ok, wantV, wantOK)
		}
	}
	check("預設 5 分鐘", "claude-api", nil, 300, true)
	check("300", "claude-api", ip(300), 300, true)
	check("3600", "claude-api", ip(3600), 3600, true)
	check("不認得的值回預設", "claude-api", ip(999), 300, true)
	check("其他 kind 不受 bot 設定影響", "claude", ip(300), 3600, true)
	check("codex 沒有 TTL", "codex", ip(3600), 0, false)
	if _, ok := TTLSecs("claude-api"); ok {
		t.Fatal("claude-api 的 TTL 要由回合決定，不走 TTLSecs")
	}
	if !tracksActivity("claude-api") || tracksActivity("grok") || !tracksActivity("codex") {
		t.Fatal("tracks_activity 判斷錯")
	}
}

func TestTakesTheLatestOfTurnStatuslineAndBlocked(t *testing.T) {
	last := done("2026-10-04T11:00:00.000Z")
	got := Derive("claude", sp("idle"), nil, last, sp("2026-10-04T19:10:00+08:00"), testNow)
	if got == nil || *got != "2026-10-04T11:10:00.000Z" {
		t.Fatalf("statusline 較晚：got %v", got)
	}
	got = Derive("claude", sp("idle"), nil, last, sp("2026-10-04T10:00:00.000Z"), testNow)
	if got == nil || *got != "2026-10-04T11:00:00.000Z" {
		t.Fatalf("turn 較晚：got %v", got)
	}
	since := sp("2026-10-04T11:30:00.000Z")
	got = Derive("codex", sp("blocked"), since, last, nil, testNow)
	if got == nil || *got != "2026-10-04T11:30:00.000Z" {
		t.Fatalf("blocked 較晚：got %v", got)
	}
	got = Derive("codex", sp("idle"), since, last, nil, testNow)
	if got == nil || *got != "2026-10-04T11:00:00.000Z" {
		t.Fatalf("idle 不看 blocked：got %v", got)
	}
	if got := Derive("claude", sp("idle"), nil, nil, nil, testNow); got != nil {
		t.Fatalf("沒有任何來源應回 nil，got %v", *got)
	}
}

func TestATurnInProgressIsHot(t *testing.T) {
	if got := Derive("claude", sp("working"), nil, done("2026-10-04T08:00:00.000Z"), nil, testNow); got == nil || *got != testNow {
		t.Fatalf("working 應回現在：got %v", got)
	}
	inFlight := &LastTurn{Status: "in_flight"}
	if got := Derive("codex", sp("idle"), nil, inFlight, nil, testNow); got == nil || *got != testNow {
		t.Fatalf("in_flight 應回現在：got %v", got)
	}
}

func TestDeriveReturnsNowVerbatim(t *testing.T) {
	odd := "2026-10-04T12:00:00Z"
	if got := Derive("claude", sp("working"), nil, nil, nil, odd); got == nil || *got != odd {
		t.Fatalf("進行中回傳的 now 不改寫：got %v", got)
	}
}

func TestGrokNeverCarriesACountdown(t *testing.T) {
	if got := Derive("grok", sp("working"), nil, done(testNow), sp(testNow), testNow); got != nil {
		t.Fatalf("grok 不該有 last_api_at，got %v", *got)
	}
}

func TestCompactedSinceUsesTheSkew(t *testing.T) {
	last := &LastTurn{Status: "completed", CompletedAt: sp("2026-10-04T10:05:00.000Z"), CompactedAt: sp("2026-10-04T11:00:00.000Z")}
	if !CompactedSince(sp("2026-10-04T11:00:29.000Z"), last) {
		t.Fatal("壓縮早於活動不超過 30 秒，應視為壓縮之後")
	}
	if !CompactedSince(sp("2026-10-04T11:00:30.000Z"), last) {
		t.Fatal("差恰好 30 秒仍算壓縮之後")
	}
	if CompactedSince(sp("2026-10-04T11:00:31.000Z"), last) {
		t.Fatal("活動比壓縮晚超過 30 秒，不算壓縮之後")
	}
	if CompactedSince(nil, last) || CompactedSince(sp(testNow), nil) || CompactedSince(sp(testNow), &LastTurn{}) {
		t.Fatal("缺任一來源應回 false")
	}
}

func TestParseTSAcceptsOffsetsAndDropsGarbage(t *testing.T) {
	if got := Derive("claude", sp("idle"), nil, nil, sp("not-a-time"), testNow); got != nil {
		t.Fatalf("解不開的時間應被丟掉，got %v", *got)
	}
	if got := Derive("claude", sp("idle"), nil, nil, sp("2026-10-04T19:10:00.5+08:00"), testNow); got == nil || *got != "2026-10-04T11:10:00.500Z" {
		t.Fatalf("帶偏移與小數秒要換成 UTC 毫秒：got %v", got)
	}
}
