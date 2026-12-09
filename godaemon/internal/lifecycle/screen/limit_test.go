package screen

import (
	"os"
	"strconv"
	"strings"
	"testing"
	"time"
)

const codexLimitHit = "ERROR: You've hit your usage limit. Upgrade to Pro (https://chatgpt.com/explore/pro), or try again at Aug 8th, 2025 1:47 PM.\n"

const codexLimitHitWrapped = "› ping\n\n" +
	"■ You've hit your usage\n" +
	"limit. Upgrade to Pro\n" +
	"(https://chatgpt.com/ex\n" +
	"plore/pro),\n" +
	"visit\n" +
	"https://chatgpt.com/cod\n" +
	"ex/settings/usage\n" +
	"to purchase more\n" +
	"credits or try again at\n" +
	"1:32 PM.\n\n" +
	"› Ask Codex to do anyt\n\n" +
	"  gpt-5.6-luna max fas…\n"

const codexLimitHitTwoRows = "› AGM 交辦：…\n\n" +
	"■ You've hit your usage limit. Upgrade to Pro (https://chatgpt.com/explore/pro), visit\n" +
	"https://chatgpt.com/codex/settings/usage to purchase more credits or try again at 5:07 AM.\n\n" +
	"  1 background terminal running · /ps to view · /stop to close\n"

const codexStartup = "╭────────────────────────────────────────────╮\n" +
	"│ >_ OpenAI Codex (v0.153.4)                  │\n" +
	"╰────────────────────────────────────────────╯\n\n" +
	"  Tip: Use /init to create an AGENTS.md.\n\n" +
	"• You have 1 usage limit reset available. Run /usage to use one.\n\n" +
	"› Write tests for @filename\n"

func TestCodexUsageResetHintIsCapturedWithoutTheBullet(t *testing.T) {
	got := CodexUsageNoticeLines(codexStartup)
	if len(got) != 1 || got[0] != "You have 1 usage limit reset available. Run /usage to use one." {
		t.Fatalf("got %q", got)
	}
}

func TestCodexLimitHitIsCapturedAsNotice(t *testing.T) {
	lines := CodexUsageNoticeLines(codexLimitHit)
	if len(lines) != 1 {
		t.Fatalf("got %q", lines)
	}
	if !strings.Contains(strings.ToLower(lines[0]), "hit your usage limit") || !strings.HasPrefix(lines[0], "ERROR:") {
		t.Fatalf("notice %q", lines[0])
	}
	got, ok := CodexLimitHitLine("ERROR: You've hit your usage limit. Upgrade to Pro, or try again at Sep 6th, 2026 3:00 PM.")
	if !ok || !strings.Contains(got, "hit your usage limit") {
		t.Fatalf("got %q ok=%v", got, ok)
	}
	if _, ok := CodexLimitHitLine("• ordinary assistant text"); ok {
		t.Fatal("ordinary text read as a limit hit")
	}
}

func TestCodexLimitHitSurvivesNarrowPaneWrap(t *testing.T) {
	lines := CodexUsageNoticeLines(codexLimitHitWrapped)
	if len(lines) != 1 {
		t.Fatalf("got %q", lines)
	}
	n := strings.ToLower(lines[0])
	for _, want := range []string{"hit your usage", "limit", "try again"} {
		if !strings.Contains(n, want) {
			t.Fatalf("%q lacks %q", lines[0], want)
		}
	}
}

func TestCodexLimitHitKeepsTheResetHalfOffTheNextRow(t *testing.T) {
	lines := CodexUsageNoticeLines(codexLimitHitTwoRows)
	if len(lines) != 1 {
		t.Fatalf("got %q", lines)
	}
	n := strings.ToLower(lines[0])
	if !strings.Contains(n, "hit your usage limit") || !strings.Contains(n, "try again at 5:07 am") {
		t.Fatalf("reset half lost: %q", n)
	}
	if _, ok := ParseCodexTryAgain(lines[0]); !ok {
		t.Fatal("reset time not parsed")
	}
	if got := CodexUsageNoticeLines(codexLimitHit); len(got) != 1 {
		t.Fatalf("single banner: %q", got)
	}
}

func TestCodexSpendLimitNamesTheScopeThatWasHit(t *testing.T) {
	for _, c := range []struct{ line, scope string }{
		{"■ Your API organization has reached its spend limit.", "organization"},
		{"ERROR: Your API project has reached its spend limit.", "project"},
		{"■ Your API key has reached its spend limit.", "key"},
		{"■ Your account has reached its spending limit.", "account"},
	} {
		got, ok := CodexLimitHitLine(c.line)
		if !ok {
			t.Fatalf("%s not read", c.line)
		}
		if !strings.HasPrefix(got, "ERROR: ") || !strings.Contains(got, c.scope) {
			t.Fatalf("got %q", got)
		}
		if !IsSpendLimit(got) {
			t.Fatalf("%q not a spend limit", got)
		}
	}
	usage, ok := CodexLimitHitLine("■ You've hit your usage limit. Try again at 5:00 AM.")
	if !ok {
		t.Fatal("usage banner not read")
	}
	if IsSpendLimit(usage) {
		t.Fatalf("%q read as spend limit", usage)
	}
}

func TestAWrappedSpendLimitBannerIsRead(t *testing.T) {
	screen := "› ping\n\n■ Your API organization has\nreached its spend limit.\n\n› Ask Codex to do anything\n\n  gpt-6-sol medium · ~/p\n"
	lines := CodexUsageNoticeLines(screen)
	if len(lines) != 1 {
		t.Fatalf("got %q", lines)
	}
	if !strings.Contains(lines[0], "organization") || !IsSpendLimit(lines[0]) {
		t.Fatalf("got %q", lines)
	}
}

func TestASpendLimitSentenceInTheReplyIsNotALimitHit(t *testing.T) {
	for _, no := range []string{
		"• Your API project has reached its spend limit, so I stopped the run.",
		"Your API project has reached its spend limit.",
		"> Your API key has reached its spend limit.",
		"  └ Your API project has reached its spend limit.",
		"  └ ■ Your API organization has reached its spend limit.",
		"  └ +ERROR: Your API project has reached its spend limit.",
	} {
		if _, ok := CodexLimitHitLine(no); ok {
			t.Fatalf("%q read as a limit hit", no)
		}
	}
	quoted := "› 讀一下這個\n\n• Ran cat notes.txt\n  └ Your API project has reached its spend limit.\n\n• 讀完了，這是舊的紀錄。\n\n› Ask Codex to do anything\n\n  gpt-6-sol medium · ~/p\n"
	if got := CodexUsageNoticeLines(quoted); len(got) != 0 {
		t.Fatalf("quoted: %q", got)
	}
	wrapped := "› 讀一下\n\n■ Your API organization has\nreached its spend limit.\n\n• 讀完了，這是舊的紀錄。\n\n› Ask Codex to do anything\n"
	if got := CodexUsageNoticeLines(wrapped); len(got) != 0 {
		t.Fatalf("wrapped quote: %q", got)
	}
}

func TestCodexBannerReadsInTheHostsOwnZone(t *testing.T) {
	now := time.Date(2026, 9, 19, 8, 0, 0, 0, time.UTC)
	got, ok := parseCodexTryAgainAt("try again at Sep 19th, 2026 6:43 PM", now)
	if !ok || got != "2026-09-19T18:43:00.000Z" {
		t.Fatalf("utc: %q %v", got, ok)
	}
	tpe := now.In(time.FixedZone("UTC+8", 8*3600))
	got, ok = parseCodexTryAgainAt("try again at Sep 19th, 2026 6:43 PM", tpe)
	if !ok || got != "2026-09-19T10:43:00.000Z" {
		t.Fatalf("tpe: %q %v", got, ok)
	}
	got, ok = ParseCodexTryAgainOffset("try again at Sep 19th, 2099 6:43 PM", 0)
	if !ok || got != "2099-09-19T18:43:00.000Z" {
		t.Fatalf("offset: %q %v", got, ok)
	}
}

func minutesBetween(t *testing.T, rfc, now string) int64 {
	t.Helper()
	got, err := time.Parse("2006-01-02T15:04:05.000Z", rfc)
	if err != nil {
		t.Fatalf("parse %q: %v", rfc, err)
	}
	n, err := time.Parse(time.RFC3339, now)
	if err != nil {
		t.Fatal(err)
	}
	return int64(got.Sub(n).Seconds()) / 60
}

func TestABannerThatJustWentStaleDoesNotRollToTomorrow(t *testing.T) {
	now := time.Date(2026, 9, 13, 22, 15, 22, 0, time.Local)
	got, ok := parseCodexTryAgainAt("ERROR: You've hit your usage limit, or try again at 10:15 PM.", now)
	if !ok {
		t.Fatal("no time")
	}
	mins := minutesBetween(t, got, now.Format(time.RFC3339))
	if mins < 4 || mins > 6 {
		t.Fatalf("got %s (%d min)", got, mins)
	}
}

func TestAClockTimeLongPastIsAStaleBannerNotTomorrow(t *testing.T) {
	now := time.Date(2026, 9, 14, 8, 53, 3, 0, time.Local)
	got, ok := parseCodexTryAgainAt("ERROR: You've hit your usage limit. Upgrade to Pro, visit …/usage to purchase more credits or try again at 3:22 AM.", now)
	if !ok {
		t.Fatal("no time")
	}
	mins := minutesBetween(t, got, now.Format(time.RFC3339))
	if mins < 4 || mins > 6 {
		t.Fatalf("got %s (%d min)", got, mins)
	}
}

func TestAClockTimeLaterTodayIsTakenAtFaceValue(t *testing.T) {
	now := time.Date(2026, 9, 14, 8, 53, 3, 0, time.Local)
	got, ok := parseCodexTryAgainAt("or try again at 11:30 AM.", now)
	if !ok {
		t.Fatal("no time")
	}
	dt, err := time.Parse("2006-01-02T15:04:05.000Z", got)
	if err != nil {
		t.Fatal(err)
	}
	local := dt.In(time.Local)
	if local.Hour() != 11 || local.Minute() != 30 {
		t.Fatalf("got %s", got)
	}
	if local.Year() != now.Year() || local.YearDay() != now.YearDay() {
		t.Fatalf("not today: %s", got)
	}
}

func TestCodexTryAgainWithoutADateIsAlwaysToday(t *testing.T) {
	now := time.Now()
	at := func(h int) string {
		hour := h % 12
		if hour == 0 {
			hour = 12
		}
		suffix := "PM"
		if h < 12 {
			suffix = "AM"
		}
		return "ERROR: You've hit your usage limit. Upgrade to Pro, or try again at " +
			strconv.Itoa(hour) + ":07 " + suffix + "."
	}
	for h := 0; h < 24; h++ {
		candidate := time.Date(now.Year(), now.Month(), now.Day(), h, 7, 0, 0, time.Local)
		parsed, ok := parseCodexTryAgainAt(at(h), now)
		if !ok {
			t.Fatalf("hour %d did not parse", h)
		}
		dt, err := time.Parse("2006-01-02T15:04:05.000Z", parsed)
		if err != nil {
			t.Fatal(err)
		}
		local := dt.In(time.Local)
		if candidate.After(now) {
			if local.Hour() != h || local.Minute() != 7 {
				t.Fatalf("hour %d: %s", h, parsed)
			}
			if local.YearDay() != now.YearDay() || local.Year() != now.Year() {
				t.Fatalf("not today: %s", parsed)
			}
		} else {
			mins := int64(dt.Sub(now).Seconds()) / 60
			if mins < 4 || mins > 6 {
				t.Fatalf("hour %d should retry in minutes: %s (%d)", h, parsed, mins)
			}
		}
	}
	r, ok := parseCodexTryAgainAt("try again at Aug 8th 1:47 PM.", now)
	if !ok {
		t.Fatal("no time")
	}
	dt, _ := time.Parse("2006-01-02T15:04:05.000Z", r)
	local := dt.In(time.Local)
	if local.Month() != time.August || local.Day() != 8 {
		t.Fatalf("got %s", r)
	}
	if !dt.After(now) {
		t.Fatalf("%s is not after now", r)
	}
}

func TestAResetLaterTodayThatIsFarAwayIsStillTakenAtFaceValue(t *testing.T) {
	now := time.Date(2026, 9, 16, 9, 0, 0, 0, time.Local)
	got, ok := parseCodexTryAgainAt("ERROR: You've hit your usage limit. Upgrade to Pro, or try again at 11:40 PM.", now)
	if !ok {
		t.Fatal("no time")
	}
	dt, err := time.Parse("2006-01-02T15:04:05.000Z", got)
	if err != nil {
		t.Fatal(err)
	}
	local := dt.In(time.Local)
	if local.Hour() != 23 || local.Minute() != 40 || local.YearDay() != now.YearDay() {
		t.Fatalf("got %s", got)
	}
}

func TestCodexTryAgainAtParsesReset(t *testing.T) {
	r, ok := ParseCodexTryAgain("ERROR: You've hit your usage limit. Upgrade to Pro, or try again at Aug 8th, 2025 1:47 PM.")
	if !ok || !strings.HasPrefix(r, "2025-08-08T") {
		t.Fatalf("got %q %v", r, ok)
	}
}

func TestGrokWeeklyLimitScreenIsReadAsALimitHit(t *testing.T) {
	raw, err := os.ReadFile("testdata/grok_limit_hit.txt")
	if err != nil {
		t.Fatal(err)
	}
	lines := GrokLimitNoticeLines(string(raw))
	hasBalance, hasWeekly := false, false
	for _, l := range lines {
		hasBalance = hasBalance || strings.Contains(l, "usage balance exhausted")
		hasWeekly = hasWeekly || strings.Contains(l, "You hit your weekly limit")
	}
	if !hasBalance || !hasWeekly {
		t.Fatalf("lines %q", lines)
	}
	seen := map[string]bool{}
	for _, l := range lines {
		if seen[l] {
			t.Fatalf("duplicate %q", l)
		}
		seen[l] = true
	}
	if got := GrokLimitNoticeLines("⏺ 做完了\n  ❯ \n"); len(got) != 0 {
		t.Fatalf("plain reply: %q", got)
	}
	if _, ok := GrokLimitHitLine("  ┃  1 (○) Upgrade tier      Upgrade to a higher tier"); ok {
		t.Fatal("menu row read as a hit")
	}
	if _, ok := GrokLimitHitLine("Request failed (402): something else"); ok {
		t.Fatal("unrelated 402 read as a hit")
	}
	if _, ok := GrokLimitHitLine("┃  Turn failed: Request failed (402): Grok Build usage balance exhausted"); !ok {
		t.Fatal("balance line not read")
	}
}

func TestGrokLimitWindowPicksTheWindowTheBannerNames(t *testing.T) {
	for _, c := range []struct {
		line   string
		window string
		hours  int64
	}{
		{"You hit your weekly limit.", "seven_day", 24 * 7},
		{"You hit your session limit", "five_hour", 5},
		{"You hit your 5-hour limit", "five_hour", 5},
		{"You hit your daily limit", "", 24},
		{"Turn failed: usage balance exhausted", "", 5},
	} {
		w, h := GrokLimitWindow(c.line)
		if w != c.window || h != c.hours {
			t.Fatalf("%q: got (%q,%d)", c.line, w, h)
		}
	}
}
