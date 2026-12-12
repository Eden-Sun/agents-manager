package turnerror_test

import (
	"context"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/quota"
)

func isoOf(t time.Time) string {
	return t.UTC().Format("2006-01-02T15:04:05.000Z")
}

func seedAgyWindows(t *testing.T, q *fakeQuotaAccess, key ports.QuotaKey, fiveUsed float64, fiveReset time.Time, sevenUsed float64, sevenReset time.Time) {
	t.Helper()
	q.snaps[key] = &ports.QuotaSnapshot{
		Source:    "agy-usage",
		Host:      "local",
		UpdatedAt: isoOf(time.Now().UTC()),
		FiveHour:  &ports.Window{UsedPct: fiveUsed, ResetsAt: ptrStr(isoOf(fiveReset))},
		SevenDay:  &ports.Window{UsedPct: sevenUsed, ResetsAt: ptrStr(isoOf(sevenReset))},
	}
}

func TestAnAgyWeeklyHitKeepsTheScreenTimeAndDoesNotSaturateTheFiveHourWindow(t *testing.T) {
	t.Parallel()
	host := &fakeLimitHost{}
	m, q, _, bot := hostMarker(t, "agy", host)
	bot.Model = ptrStr("gemini-3.8-flash-medium")
	bot.Kind = "agy"
	key := ports.QuotaKey("agy:local:cc-a")
	now := time.Now().UTC()
	seedAgyWindows(t, q, key, 9, now.Add(3*time.Hour+47*time.Minute), 99.9, now.Add(10*time.Hour+30*time.Minute+31*time.Second))
	ctx := context.Background()
	line := "Individual quota reached. Please upgrade your subscription to increase your limits. Resets in 10h30m31s."
	if err := m.MarkAgyLimitHit(ctx, bot, line); err != nil {
		t.Fatal(err)
	}
	snap := q.snaps[key]
	if snap == nil || snap.LimitHit == nil {
		t.Fatal("no limit hit stored")
	}
	if snap.LimitHit.Bucket == nil || *snap.LimitHit.Bucket != quota.AgyGeminiWeeklyBucket {
		t.Fatalf("want weekly bucket, got %v", snap.LimitHit.Bucket)
	}
	until, ok := quota.ParseUTC(*snap.LimitHit.Until)
	if !ok {
		t.Fatalf("unparseable until %q", *snap.LimitHit.Until)
	}
	want := now.Add(10*time.Hour + 30*time.Minute + 31*time.Second)
	if until.Before(want.Add(-5*time.Second)) || until.After(want.Add(5*time.Second)) {
		t.Fatalf("until = %s, want screen absolute ~%s", until, want)
	}
	if snap.FiveHour.UsedPct != 9 {
		t.Fatalf("weekly hit must not write the 5h window to 100%%, got %v", snap.FiveHour.UsedPct)
	}
	if snap.SevenDay.UsedPct != 100 {
		t.Fatalf("weekly window should be saturated, got %v", snap.SevenDay.UsedPct)
	}
	if err := m.MarkAgyLimitHit(ctx, bot, "Individual quota reached. Please upgrade your subscription to increase your limits. Resets in 10h29m40s."); err != nil {
		t.Fatal(err)
	}
	snap = q.snaps[key]
	if snap.LimitHit == nil || snap.LimitHit.Bucket == nil || *snap.LimitHit.Bucket != quota.AgyGeminiWeeklyBucket {
		t.Fatalf("same message with a new countdown stays the weekly hit: %+v", snap.LimitHit)
	}
	until2, _ := quota.ParseUTC(*snap.LimitHit.Until)
	if until2.Before(until) {
		t.Fatalf("kept record must hold the newest time: %s before %s", until2, until)
	}
}

func TestARealFiveHourAgyHitStaysFiveHour(t *testing.T) {
	t.Parallel()
	host := &fakeLimitHost{}
	m, q, _, bot := hostMarker(t, "agy", host)
	bot.Model = ptrStr("gemini-3.8-flash-medium")
	bot.Kind = "agy"
	key := ports.QuotaKey("agy:local:cc-a")
	now := time.Now().UTC()
	seedAgyWindows(t, q, key, 92, now.Add(90*time.Minute), 40, now.Add(90*time.Hour))
	ctx := context.Background()
	if err := m.MarkAgyLimitHit(ctx, bot, "Individual quota reached. Please upgrade your subscription to increase your limits. Resets in 1h30m0s."); err != nil {
		t.Fatal(err)
	}
	snap := q.snaps[key]
	if snap == nil || snap.LimitHit == nil || snap.LimitHit.Bucket == nil || *snap.LimitHit.Bucket != quota.AgyGeminiBucket {
		t.Fatalf("want 5h bucket, got %+v", snap.LimitHit)
	}
	if snap.FiveHour.UsedPct != 100 {
		t.Fatalf("5h window should be saturated, got %v", snap.FiveHour.UsedPct)
	}
	if snap.SevenDay.UsedPct != 40 {
		t.Fatalf("5h hit must not saturate the weekly window, got %v", snap.SevenDay.UsedPct)
	}
}

func TestAClaudeGPTWeeklyAgyHitUsesItsOwnPool(t *testing.T) {
	t.Parallel()
	host := &fakeLimitHost{}
	m, q, _, bot := hostMarker(t, "agy", host)
	bot.Model = ptrStr("claude-opus-5-5-high")
	bot.Kind = "agy"
	key := ports.QuotaKey("agy:local:cc-a")
	now := time.Now().UTC()
	q.snaps[key] = &ports.QuotaSnapshot{
		Source:            "agy-usage",
		Host:              "local",
		UpdatedAt:         isoOf(now),
		FiveHour:          &ports.Window{UsedPct: 9, ResetsAt: ptrStr(isoOf(now.Add(time.Hour)))},
		SevenDay:          &ports.Window{UsedPct: 10, ResetsAt: ptrStr(isoOf(now.Add(24 * time.Hour)))},
		ClaudeGPTFiveHour: &ports.Window{UsedPct: 34, ResetsAt: ptrStr(isoOf(now.Add(4 * time.Hour)))},
		ClaudeGPTWeekly:   &ports.Window{UsedPct: 99.9, ResetsAt: ptrStr(isoOf(now.Add(26 * time.Hour)))},
	}
	ctx := context.Background()
	if err := m.MarkAgyLimitHit(ctx, bot, "Individual quota reached. Please upgrade your subscription to increase your limits. Resets in 26h0m0s."); err != nil {
		t.Fatal(err)
	}
	snap := q.snaps[key]
	if snap == nil || snap.LimitHit == nil || snap.LimitHit.Bucket == nil || *snap.LimitHit.Bucket != quota.AgyClaudeGPTWeeklyBucket {
		t.Fatalf("want claude_gpt weekly bucket, got %+v", snap.LimitHit)
	}
	if snap.ClaudeGPTWeekly.UsedPct != 100 {
		t.Fatalf("claude/gpt weekly window should be saturated, got %v", snap.ClaudeGPTWeekly.UsedPct)
	}
	if snap.ClaudeGPTFiveHour.UsedPct != 34 {
		t.Fatalf("claude/gpt 5h window must not be saturated, got %v", snap.ClaudeGPTFiveHour.UsedPct)
	}
	if snap.FiveHour.UsedPct != 9 || snap.SevenDay.UsedPct != 10 {
		t.Fatalf("gemini windows untouched, got %v/%v", snap.FiveHour.UsedPct, snap.SevenDay.UsedPct)
	}
}

func TestAClaudeGPTFiveHourHitDoesNotMergeIntoAStandingGeminiWeeklyHit(t *testing.T) {
	t.Parallel()
	host := &fakeLimitHost{}
	m, q, _, bot := hostMarker(t, "agy", host)
	bot.Model = ptrStr("claude-opus-5-5-high")
	bot.Kind = "agy"
	key := ports.QuotaKey("agy:local:cc-a")
	now := time.Now().UTC()
	q.snaps[key] = &ports.QuotaSnapshot{
		Source:            "agy-usage",
		Host:              "local",
		UpdatedAt:         isoOf(now),
		FiveHour:          &ports.Window{UsedPct: 9, ResetsAt: ptrStr(isoOf(now.Add(3*time.Hour + 47*time.Minute)))},
		SevenDay:          &ports.Window{UsedPct: 99.9, ResetsAt: ptrStr(isoOf(now.Add(26 * time.Hour)))},
		ClaudeGPTFiveHour: &ports.Window{UsedPct: 92, ResetsAt: ptrStr(isoOf(now.Add(3 * time.Hour)))},
		ClaudeGPTWeekly:   &ports.Window{UsedPct: 40, ResetsAt: ptrStr(isoOf(now.Add(90 * time.Hour)))},
		LimitHit: &ports.LimitHit{
			Message: "Individual quota reached. Please upgrade your subscription to increase your limits. Resets in 26h0m0s.",
			Until:   ptrStr(isoOf(now.Add(26 * time.Hour))),
			At:      isoOf(now.Add(-time.Hour)),
			Bucket:  ptrStr(quota.AgyGeminiWeeklyBucket),
		},
	}
	ctx := context.Background()
	if err := m.MarkAgyLimitHit(ctx, bot, "Individual quota reached. Please upgrade your subscription to increase your limits. Resets in 3h0m0s."); err != nil {
		t.Fatal(err)
	}
	snap := q.snaps[key]
	if snap.LimitHit == nil || snap.LimitHit.Bucket == nil || *snap.LimitHit.Bucket != quota.AgyClaudeGPTBucket {
		t.Fatalf("want the claude/gpt 5h bucket, got %+v", snap.LimitHit)
	}
	until, ok := quota.ParseUTC(*snap.LimitHit.Until)
	if !ok {
		t.Fatalf("unparseable until %q", *snap.LimitHit.Until)
	}
	want := now.Add(3 * time.Hour)
	if until.Before(want.Add(-5*time.Second)) || until.After(want.Add(5*time.Second)) {
		t.Fatalf("until = %s, want the new hit's screen time ~%s, not the gemini weekly recovery", until, want)
	}
	if snap.ClaudeGPTFiveHour.UsedPct != 100 {
		t.Fatalf("claude/gpt 5h window should be saturated, got %v", snap.ClaudeGPTFiveHour.UsedPct)
	}
	if snap.ClaudeGPTWeekly.UsedPct != 40 {
		t.Fatalf("claude/gpt weekly window must stay untouched, got %v", snap.ClaudeGPTWeekly.UsedPct)
	}
	if snap.SevenDay.UsedPct != 99.9 {
		t.Fatalf("the other pool's weekly window must not be written by this hit, got %v", snap.SevenDay.UsedPct)
	}
}

func TestAGeminiFiveHourHitDoesNotMergeIntoAStandingClaudeGPTWeeklyHit(t *testing.T) {
	t.Parallel()
	host := &fakeLimitHost{}
	m, q, _, bot := hostMarker(t, "agy", host)
	bot.Model = ptrStr("gemini-3.8-flash-medium")
	bot.Kind = "agy"
	key := ports.QuotaKey("agy:local:cc-a")
	now := time.Now().UTC()
	q.snaps[key] = &ports.QuotaSnapshot{
		Source:            "agy-usage",
		Host:              "local",
		UpdatedAt:         isoOf(now),
		FiveHour:          &ports.Window{UsedPct: 92, ResetsAt: ptrStr(isoOf(now.Add(2 * time.Hour)))},
		SevenDay:          &ports.Window{UsedPct: 40, ResetsAt: ptrStr(isoOf(now.Add(90 * time.Hour)))},
		ClaudeGPTFiveHour: &ports.Window{UsedPct: 34, ResetsAt: ptrStr(isoOf(now.Add(4 * time.Hour)))},
		ClaudeGPTWeekly:   &ports.Window{UsedPct: 99.9, ResetsAt: ptrStr(isoOf(now.Add(26 * time.Hour)))},
		LimitHit: &ports.LimitHit{
			Message: "Individual quota reached. Please upgrade your subscription to increase your limits. Resets in 26h0m0s.",
			Until:   ptrStr(isoOf(now.Add(26 * time.Hour))),
			At:      isoOf(now.Add(-time.Hour)),
			Bucket:  ptrStr(quota.AgyClaudeGPTWeeklyBucket),
		},
	}
	ctx := context.Background()
	if err := m.MarkAgyLimitHit(ctx, bot, "Individual quota reached. Please upgrade your subscription to increase your limits. Resets in 2h0m0s."); err != nil {
		t.Fatal(err)
	}
	snap := q.snaps[key]
	if snap.LimitHit == nil || snap.LimitHit.Bucket == nil || *snap.LimitHit.Bucket != quota.AgyGeminiBucket {
		t.Fatalf("want the gemini 5h bucket, got %+v", snap.LimitHit)
	}
	until, ok := quota.ParseUTC(*snap.LimitHit.Until)
	if !ok {
		t.Fatalf("unparseable until %q", *snap.LimitHit.Until)
	}
	want := now.Add(2 * time.Hour)
	if until.Before(want.Add(-5*time.Second)) || until.After(want.Add(5*time.Second)) {
		t.Fatalf("until = %s, want the new hit's screen time ~%s, not the claude/gpt weekly recovery", until, want)
	}
	if snap.FiveHour.UsedPct != 100 {
		t.Fatalf("gemini 5h window should be saturated, got %v", snap.FiveHour.UsedPct)
	}
	if snap.SevenDay.UsedPct != 40 {
		t.Fatalf("gemini weekly window must stay untouched, got %v", snap.SevenDay.UsedPct)
	}
	if snap.ClaudeGPTWeekly.UsedPct != 99.9 {
		t.Fatalf("the other pool's weekly window must not be written by this hit, got %v", snap.ClaudeGPTWeekly.UsedPct)
	}
}
