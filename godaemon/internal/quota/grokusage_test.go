package quota

import (
	"strings"
	"testing"
	"time"
	_ "time/tzdata"
)

const grokScreen = "  /private/tmp                                                        1.5K / 500K\n" +
	"     ◆ session_start  [hooks: 2]\n" +
	"        ┌──────────────────────────────────────────────────── [✗] ─┐\n" +
	"        │  Context usage  Usage limit  Session info                │\n" +
	"        │──────────────────────────────────────────────────────────│\n" +
	"        │  Weekly limit (SuperGrok)                                │\n" +
	"        │                                                          │\n" +
	"        │  ████░░░░░░░░░░░░░░░░░░░░░░░░░░  14%                     │\n" +
	"        │  Resets: September 12, 16:28                             │\n" +
	"        │                                                          │\n" +
	"        │           Tab switch  |  ↑/↓ scroll  |  Esc close        │\n" +
	"        └──────────────────────────────────────────────────────────┘"

const grokRemoteScreen = "Weekly limit (SuperGrok)\n  ████░░  14%\n  Resets: September 12, 2027 16:28"

func rfc(t *testing.T, s string) time.Time {
	t.Helper()
	v, err := time.Parse(time.RFC3339, s)
	if err != nil {
		t.Fatal(err)
	}
	return v
}

func resetOf(t *testing.T, rest string, now time.Time) string {
	t.Helper()
	r, ok := ParseGrokReset(rest, now)
	if !ok {
		t.Fatalf("no reset parsed from %q", rest)
	}
	return r
}

func TestWeeklyLimitLandsOnSevenDay(t *testing.T) {
	q, ok := ParseGrokUsage(grokScreen, rfc(t, "2026-09-06T12:00:00+08:00"))
	if !ok || q.SevenDay == nil || q.SevenDay.UsedPct != 14 || q.FiveHour != nil {
		t.Fatalf("%+v", q)
	}
	check(t, q.Plan != nil && *q.Plan == "SuperGrok", "plan")
	equal(t, q.Source, "grok-usage", "source")
	check(t, q.SevenDay.ResetsAt != nil && strings.HasPrefix(*q.SevenDay.ResetsAt, "2026-09-12"), "reset day")
}

func TestAResetAlreadyPastBelongsToNextYear(t *testing.T) {
	check(t, strings.HasPrefix(resetOf(t, " January 3, 09:00", rfc(t, "2026-12-28T10:00:00+08:00")), "2027-01-03"), "rolls forward")
	check(t, strings.HasPrefix(resetOf(t, " January 3, 09:00", rfc(t, "2026-01-02T10:00:00+08:00")), "2026-01-03"), "this year")
}

func TestAResetThatJustPassedAcrossNewYearsEveStaysLastYear(t *testing.T) {
	equal(t, resetOf(t, " December 31, 23:00", rfc(t, "2027-01-01T00:30:00+08:00")), "2026-12-31T15:00:00.000Z", "last year")
}

func TestAnExplicitYearIsHonoured(t *testing.T) {
	check(t, strings.HasPrefix(resetOf(t, " September 12, 2027 16:28", rfc(t, "2026-09-06T12:00:00+08:00")), "2027-09-12"), "explicit year")
}

func TestARemoteGrokResetUsesTheHostOffsetNotTheDaemonTimezone(t *testing.T) {
	now := rfc(t, "2026-09-06T12:00:00Z")
	for offset, want := range map[int]string{0: "2027-09-12T16:28:00.000Z", 13 * 3600: "2027-09-12T03:28:00.000Z"} {
		q, ok := ParseGrokUsageRemote(grokRemoteScreen, now, &offset)
		check(t, ok && q.SevenDay.ResetsAt != nil && *q.SevenDay.ResetsAt == want, "offset reset")
	}
}

func TestARemoteGrokWithoutADetectedOffsetKeepsUsageButDoesNotGuessResetTime(t *testing.T) {
	q, ok := ParseGrokUsageRemote(grokRemoteScreen, rfc(t, "2026-09-06T12:00:00Z"), nil)
	check(t, ok && q.SevenDay.UsedPct == 14 && q.SevenDay.ResetsAt == nil, "no guessed reset")
}

func TestTheProbeParsesARemoteScreenWithThatHostsOffset(t *testing.T) {
	now := rfc(t, "2026-09-06T12:00:00Z")
	off := 13 * 3600
	q, _ := ParseGrokProbeScreen("r13", &off, grokRemoteScreen, now)
	equal(t, *q.SevenDay.ResetsAt, "2027-09-12T03:28:00.000Z", "remote offset")
	q, _ = ParseGrokProbeScreen("rnone", nil, grokRemoteScreen, now)
	check(t, q.SevenDay.ResetsAt == nil, "never detected = no offset")
	q, _ = ParseGrokProbeScreen(LocalHost, nil, grokRemoteScreen, now)
	want := FormatTime(time.Date(2027, 9, 12, 16, 28, 0, 0, time.Local).UTC())
	equal(t, *q.SevenDay.ResetsAt, want, "local uses the daemon zone")
}

func TestAnHourlyRowWouldLandOnFiveHour(t *testing.T) {
	s := "  2-hour limit (SuperGrok)\n  ██░░  7%\n  Resets: September 6, 18:00\n\n  Weekly limit (SuperGrok)\n  ████░░  40%\n  Resets: September 12, 16:28"
	q, ok := ParseGrokUsage(s, rfc(t, "2026-09-06T12:00:00+08:00"))
	check(t, ok && q.FiveHour.UsedPct == 7 && q.SevenDay.UsedPct == 40, "both rows")
}

func TestAScreenWithoutABarRowIsNotAQuota(t *testing.T) {
	_, ok := ParseGrokUsage("Context usage  Usage limit\n  Loading…", time.Now())
	check(t, !ok, "no bar")
	_, ok = ParseGrokUsage("  Context: ████░░  62%", time.Now())
	check(t, !ok, "context bar is not a limit")
}

func TestAResetInsideADSTGapIsNotMovedToNextYear(t *testing.T) {
	ny, err := time.LoadLocation("America/New_York")
	if err != nil {
		t.Fatal(err)
	}
	r, ok := ParseGrokReset(" March 8, 02:30", rfc(t, "2026-03-07T10:00:00-05:00").In(ny))
	check(t, !ok || strings.HasPrefix(r, "2026-03-08"), "gap: "+r)
}

func TestAPastYearDSTGapDoesNotHideAValidGrokResetThisYear(t *testing.T) {
	ny, err := time.LoadLocation("America/New_York")
	if err != nil {
		t.Fatal(err)
	}
	equal(t, resetOf(t, " March 9, 02:30", rfc(t, "2026-03-08T12:00:00-04:00").In(ny)), "2026-03-09T06:30:00.000Z", "this year")
}

func TestAnAmbiguousFallBackResetTakesTheEarlierInstant(t *testing.T) {
	ny, err := time.LoadLocation("America/New_York")
	if err != nil {
		t.Fatal(err)
	}
	equal(t, resetOf(t, " November 1, 2026 01:30", rfc(t, "2026-10-30T12:00:00-04:00").In(ny)), "2026-11-01T05:30:00.000Z", "earliest of the two 01:30s")
}

func TestAnImpossibleDateIsNotAReset(t *testing.T) {
	_, ok := ParseGrokReset(" February 30, 10:00", rfc(t, "2026-02-01T00:00:00Z"))
	check(t, !ok, "Feb 30")
	_, ok = ParseGrokReset(" February 3, 25:00", rfc(t, "2026-02-01T00:00:00Z"))
	check(t, !ok, "hour 25")
}
