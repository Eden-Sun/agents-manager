package classify

import (
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

func window(pct float64, resets string) *ports.Window {
	return &ports.Window{UsedPct: pct, ResetsAt: &resets}
}

func quotaFixture() *ports.QuotaSnapshot {
	return &ports.QuotaSnapshot{
		FiveHour: window(40, "5h-reset"),
		SevenDay: window(60, "7d-reset"),
		Fable:    window(10, "fable-reset"),
		Host:     "local",
	}
}

func TestAgyResetDurationsInEveryShapeAreRead(t *testing.T) {
	at := "2026-10-24T10:00:00Z"
	for _, c := range []struct{ tail, want string }{
		{"Resets in 3h 12m", "2026-10-24T13:12:00.000Z"},
		{"Resets in 3h12m.", "2026-10-24T13:12:00.000Z"},
		{"Resets in 4m 5s", "2026-10-24T10:04:05.000Z"},
		{"Resets in 13m11s.", "2026-10-24T10:13:11.000Z"},
		{"Resets in 45s", "2026-10-24T10:00:45.000Z"},
		{"Resets in 2h", "2026-10-24T12:00:00.000Z"},
		{"⚠ Individual quota reached. Resets in 1d 2h", "2026-10-25T12:00:00.000Z"},
		{"Resets in 3d 3h 59m", "2026-10-27T13:59:00.000Z"},
		{"Resets in 75h 59m", "2026-10-27T13:59:00.000Z"},
	} {
		got, ok := AgyResetUntil(c.tail, at)
		if !ok || got != c.want {
			t.Errorf("%s: got (%q, %v), want %q", c.tail, got, ok, c.want)
		}
	}
}

func TestAnUnreadableAgyResetIsNoneNotZeroOrNow(t *testing.T) {
	at := "2026-10-24T10:00:00Z"
	for _, tail := range []string{"Resets in", "Resets in soon", "Resets in 3", "Resets in 3x", "Resets in 0m", "Resets in 3h 12"} {
		if got, ok := AgyResetUntil(tail, at); ok {
			t.Errorf("%s: got %q, want none", tail, got)
		}
	}
}

func TestFableLimitBannerIsAQuotaLimitNotAConnectionError(t *testing.T) {
	line := "You've reached your Fable limit. Run /usage-credits to continue or switch models with /model."
	if !isAPIError(line) {
		t.Errorf("isAPIError(%q) = false", line)
	}
	if !IsQuotaLimit(line) {
		t.Errorf("IsQuotaLimit(%q) = false", line)
	}
	if IsQuotaLimit("API Error: Connection lost mid-response. The response above may be incomplete.") {
		t.Error("connection loss counted as a quota limit")
	}
}

func TestSpendAndFastLimitsAreNotRateLimits(t *testing.T) {
	for _, line := range []string{
		"You've hit your monthly spend limit.",
		"You've hit your fast limit",
		"You've hit your team's shared budget. Switch to another model",
	} {
		if IsQuotaLimit(line) {
			t.Errorf("IsQuotaLimit(%q) = true", line)
		}
	}
}

func TestEachBannerSaturatesItsOwnBucket(t *testing.T) {
	for _, c := range []struct{ line, bucket, until string }{
		{"You've hit your session limit · resets 4pm (Asia/Taipei)", "5h", "5h-reset"},
		{"You've hit your weekly limit · resets Sep 18", "7d", "7d-reset"},
		{"You've reached your Fable limit. Run /usage-credits to continue", "fable", "fable-reset"},
	} {
		if !IsQuotaLimit(c.line) {
			t.Fatalf("IsQuotaLimit(%q) = false", c.line)
		}
		q := quotaFixture()
		got, ok := saturateBucket(q, asciiLower(c.line), "2026-09-16T10:00:00Z")
		if !ok || got != c.until {
			t.Errorf("%s: until = (%q, %v), want %q", c.line, got, ok, c.until)
		}
		pct := map[string]float64{"5h": q.FiveHour.UsedPct, "7d": q.SevenDay.UsedPct, "fable": q.Fable.UsedPct}
		for name, p := range pct {
			if (p == 100) != (name == c.bucket) {
				t.Errorf("%s: %s=%v", c.line, name, p)
			}
		}
	}
}

func TestAModelLimitIsItsOwnBucketAndSaturatesNoBar(t *testing.T) {
	for _, c := range []struct{ line, bucket string }{
		{"You've hit your Opus limit · resets Sep 18", "opus"},
		{"You've hit your Sonnet limit · resets Sep 18", "sonnet"},
	} {
		lower := asciiLower(c.line)
		if !IsQuotaLimit(c.line) {
			t.Fatalf("IsQuotaLimit(%q) = false", c.line)
		}
		if got, ok := bucketName(lower); !ok || got != c.bucket {
			t.Errorf("bucketName(%q) = (%q, %v), want %q", lower, got, ok, c.bucket)
		}
		q := quotaFixture()
		at := "2026-09-16T10:00:00Z"
		if got, ok := saturateBucket(q, lower, at); !ok || got != "7d-reset" {
			t.Errorf("%s: until = (%q, %v), want 7d-reset", c.line, got, ok)
		}
		if q.FiveHour.UsedPct != 40 || q.SevenDay.UsedPct != 60 || q.Fable.UsedPct != 10 {
			t.Errorf("%s: bars moved: %v %v %v", c.line, q.FiveHour.UsedPct, q.SevenDay.UsedPct, q.Fable.UsedPct)
		}
		empty := quotaFixture()
		empty.SevenDay = nil
		got, ok := saturateBucket(empty, lower, at)
		if !ok {
			got, ok = fallbackUntil(lower, at)
		}
		if !ok || got != "2026-09-23T10:00:00.000Z" {
			t.Errorf("%s: expiry = (%q, %v), want 2026-09-23T10:00:00.000Z", c.line, got, ok)
		}
	}
	if got, ok := bucketName("you've hit your weekly limit"); !ok || got != "seven_day" {
		t.Errorf("weekly bucketName = (%q, %v)", got, ok)
	}
}

func TestABannerWithNoWindowReadingStillExpires(t *testing.T) {
	at := "2026-09-16T10:00:00Z"
	for _, c := range []struct{ line, want string }{
		{"You've hit your session limit", "2026-09-16T15:00:00.000Z"},
		{"You've hit your weekly limit", "2026-09-23T10:00:00.000Z"},
		{"You've hit your Fable limit", "2026-09-23T10:00:00.000Z"},
		{"You've hit your limit", "2026-09-16T15:00:00.000Z"},
	} {
		if got, ok := fallbackUntil(asciiLower(c.line), at); !ok || got != c.want {
			t.Errorf("%s: got (%q, %v), want %q", c.line, got, ok, c.want)
		}
	}
	if got, ok := fallbackUntil("session limit", "not-a-time"); ok {
		t.Errorf("unreadable time gave %q", got)
	}

	reset := "2026-09-16T12:00:00Z"
	q := &ports.QuotaSnapshot{
		FiveHour:  &ports.Window{UsedPct: 10, ResetsAt: &reset},
		UpdatedAt: at,
		Source:    "test",
		Host:      "local",
	}
	lower := "you've hit your session limit"
	until, ok := saturateBucket(q, lower, at)
	if !ok {
		until, ok = fallbackUntil(lower, at)
	}
	if !ok || until != "2026-09-16T12:00:00Z" {
		t.Errorf("until = (%q, %v), want 2026-09-16T12:00:00Z", until, ok)
	}
}

func TestTheTokenCountTrailerDoesNotHideTheLimitBanner(t *testing.T) {
	for _, c := range []struct {
		in   string
		want bool
	}{
		{"0 tokens", true},
		{"1,234 tokens", true},
		{"tokens", false},
		{"API error handling tokens", false},
	} {
		if got := isTokenCount(c.in); got != c.want {
			t.Errorf("isTokenCount(%q) = %v, want %v", c.in, got, c.want)
		}
	}
}

func TestAnOrdinaryReplyThatStartsLikeABannerIsNotAQuotaLimit(t *testing.T) {
	for _, reply := range []string{
		"You've used 80% of your weekly limit so far.",
		"You've hit your weekly goal for the sprint, nice work!",
		"You've reached your goal; the limit was raised in the config.",
		"You've hit your session limit recovery plan is in the doc.",
	} {
		if IsQuotaLimit(reply) {
			t.Errorf("IsQuotaLimit(%q) = true", reply)
		}
	}
	if !IsQuotaLimit("You've hit your session limit · resets 5pm") {
		t.Error("session limit banner not a quota limit")
	}
	if !IsQuotaLimit("You've reached your usage limit.") {
		t.Error("usage limit banner not a quota limit")
	}
}

func TestAnAgyFiveHourBannerIsAQuotaLimit(t *testing.T) {
	for _, line := range []string{
		"5-hour usage limit reached",
		"⚠ 5-hour usage limit reached.",
		"RESOURCE_EXHAUSTED (code 8): 5-hour usage limit reached",
		"5-hour usage limit reached · Select another model",
	} {
		if !IsQuotaLimit(line) {
			t.Errorf("IsQuotaLimit(%q) = false", line)
		}
		if got := KindOf(line); got != "quota_limit" {
			t.Errorf("KindOf(%q) = %q", line, got)
		}
	}
}

func TestAProseMentionOfTheFiveHourLimitIsNotABanner(t *testing.T) {
	line := "I think the 5-hour usage limit reached its cap yesterday, so…"
	if IsQuotaLimit(line) {
		t.Errorf("IsQuotaLimit(%q) = true", line)
	}
	if got := KindOf(line); got != "api_error" {
		t.Errorf("KindOf(%q) = %q", line, got)
	}
}

func TestTurnErrorKindTellsCapacityFromQuotaAndPlainAPIErrors(t *testing.T) {
	if got := KindOf(modelAtCapacity); got != "model_at_capacity" {
		t.Errorf("capacity kind = %q", got)
	}
	if got := KindOf("You've reached your 5-hour limit"); got != "quota_limit" {
		t.Errorf("quota kind = %q", got)
	}
	if got := KindOf("API Error: Connection lost mid-response."); got != "api_error" {
		t.Errorf("plain kind = %q", got)
	}
}
