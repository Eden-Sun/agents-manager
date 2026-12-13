package quota

import (
	"strings"
	"testing"
	"time"
)

const claudeScreen = `
▎ Using Opus 5 (1M context) (from .claude/settings.json) · /model
   Settings  Status   Config   Usage   Stats

   Session

   Total cost:            $0.0000
   Usage:                 0 input, 0 output, 0 cache read, 0 cache write

   Current session
   ███████████████████████████████████████            78% used
   Resets 1:20pm (Asia/Taipei)

   Current week (all models)
   ███████████████▌                                   31% used
   Resets Sep 11 at 2pm (Asia/Taipei)
   +50% weekly limits promo through Sep 13 · clau.de/cc-50-promo

   Current week (Fable)
   ███████████████████▌                               39% used
   Resets Sep 11 at 2pm (Asia/Taipei)

   What's contributing to your limits usage?
`

const claudePlain = `
You are currently using your subscription to power your Claude Code usage

Current session: 47% used · resets Sep 7 at 9:59pm (Asia/Taipei)
Current week (all models): 15% used · resets Sep 14 at 11:59am (Asia/Taipei)
Current week (Fable): 23% used · resets Sep 14 at 11:59am (Asia/Taipei)

What's contributing to your limits usage?
Last 24h · 2950 requests · 43 sessions
  83% of your usage was at >150k context
`

func atRFC(t *testing.T, s string) time.Time {
	t.Helper()
	v, err := time.Parse(time.RFC3339, s)
	if err != nil {
		t.Fatal(err)
	}
	return v
}

func windowReset(w *Window) string {
	if w == nil || w.ResetsAt == nil {
		return ""
	}
	return *w.ResetsAt
}

func TestTheStructuredUsageReportFillsEveryWindow(t *testing.T) {
	line := `{"type":"assistant","local_command_source":"<local-command-stdout>Current session: 30% used</local-command-stdout>","usage_report":{"session":{"total_cost_usd":0},"rate_limits":{"limits":[{"kind":"session","group":"session","percent":30,"resets_at":"2026-09-15T23:50:00.594923+00:00","scope":null},{"kind":"weekly_all","group":"weekly","percent":66,"resets_at":"2026-09-21T04:00:00.594948+00:00","scope":null},{"kind":"weekly_scoped","group":"weekly","percent":24,"resets_at":"2026-09-21T03:59:59.595145+00:00","scope":{"model":{"display_name":"Fable"},"surface":null}},{"kind":"weekly_scoped","group":"weekly","percent":9,"resets_at":"2026-09-21T03:59:59.595145+00:00","scope":{"model":{"display_name":"Opus"},"surface":null}}]}}}`
	screen := "$ claude -p '/usage' --output-format stream-json\n" + line + "\nAM_USAGE_DONE=0\n"
	q, ok := ParseClaudeUsageReport(screen, sp("cc1"))
	if !ok {
		t.Fatal("structured report")
	}
	if q.FiveHour.UsedPct != 30 || windowReset(q.FiveHour) != "2026-09-15T23:50:00.594Z" {
		t.Fatalf("five: %+v %s", q.FiveHour, windowReset(q.FiveHour))
	}
	if q.SevenDay.UsedPct != 66 || q.Fable.UsedPct != 24 || windowReset(q.Fable) != "2026-09-21T03:59:59.595Z" {
		t.Fatalf("seven/fable: %+v %+v", q.SevenDay, q.Fable)
	}
	if *q.Account != "cc1" || q.Source != "claude-usage" {
		t.Fatalf("%+v", q)
	}
}

func TestAKeepAliveLineBeforeTheUsageReportIsIgnored(t *testing.T) {
	report := `{"type":"assistant","usage_report":{"rate_limits":{"limits":[{"kind":"session","percent":12,"resets_at":"2026-09-15T23:50:00+00:00","scope":null}]}}}`
	screen := "{\"type\":\"keep_alive\"}\n{\"type\":\"keep_alive\",\"session_id\":\"s\"}\n" + report + "\nAM_USAGE_DONE=0\n"
	q, ok := ParseClaudeUsageReport(screen, sp("cc0"))
	if !ok || q.FiveHour.UsedPct != 12 {
		t.Fatalf("%+v", q)
	}
	if _, ok := ParseClaudeUsageReport("{\"type\":\"keep_alive\"}\n", nil); ok {
		t.Fatal("keep_alive alone")
	}
}

func TestAVersionedFableNameStillFillsTheFableWindow(t *testing.T) {
	row := func(name string) string {
		return `{"usage_report":{"rate_limits":{"limits":[{"kind":"weekly_scoped","percent":41,"resets_at":"2026-09-21T03:59:59+00:00","scope":{"model":{"display_name":"` + name + `"}}}]}}}`
	}
	for _, n := range []string{"Fable 5.1", "fable"} {
		if q, ok := ParseClaudeUsageReport(row(n), nil); !ok || q.Fable == nil || q.Fable.UsedPct != 41 {
			t.Fatalf("%s: %+v", n, q)
		}
	}
	for _, n := range []string{"Opus 5", "Fabled"} {
		if _, ok := ParseClaudeUsageReport(row(n), nil); ok {
			t.Fatalf("%s is not fable", n)
		}
	}
}

func TestAPlainTextUsageScreenIsLeftToTheTextParser(t *testing.T) {
	screen := "Current session: 30% used · resets Sep 16 at 7:50am\nAM_USAGE_DONE=0\n"
	if _, ok := ParseClaudeUsageReport(screen, nil); ok {
		t.Fatal("not json")
	}
	if _, ok := ParseClaudeUsage(screen, atRFC(t, "2026-09-15T20:00:00+08:00"), nil); !ok {
		t.Fatal("text parser")
	}
	if _, ok := ParseClaudeUsageReport(`{"usage_report":{"rate_limits":{"limi`, nil); ok {
		t.Fatal("truncated")
	}
}

func TestALongUnwrappedUsageReportLineParses(t *testing.T) {
	line := `{"usage_report":{"pad":"` + strings.Repeat("x", 6000) + `","rate_limits":{"limits":[{"kind":"session","percent":95,"resets_at":"2026-10-14T18:00:00Z"},{"kind":"weekly_all","percent":81,"resets_at":"2026-10-19T23:59:00Z"}]}}}`
	q, ok := ParseClaudeUsageReport(line, sp("cc1"))
	if !ok || q.FiveHour.UsedPct != 95 || q.SevenDay.UsedPct != 81 {
		t.Fatalf("%+v", q)
	}
}

func TestSessionAndWeekAllModelsMap(t *testing.T) {
	q, ok := ParseClaudeUsage(claudeScreen, atRFC(t, "2026-09-06T10:00:00+08:00"), sp("cc0"))
	if !ok {
		t.Fatal("parse")
	}
	if q.FiveHour.UsedPct != 78 || q.SevenDay.UsedPct != 31 || q.Fable.UsedPct != 39 {
		t.Fatalf("%+v %+v %+v", q.FiveHour, q.SevenDay, q.Fable)
	}
	if !strings.HasPrefix(windowReset(q.Fable), "2026-09-11") || !strings.HasPrefix(windowReset(q.SevenDay), "2026-09-11") {
		t.Fatal(windowReset(q.Fable), windowReset(q.SevenDay))
	}
	if r := windowReset(q.FiveHour); !strings.Contains(r, "T05:20:00") {
		t.Fatal(r)
	}
	if q.Source != "claude-usage" || *q.Account != "cc0" {
		t.Fatalf("%+v", q)
	}
}

func TestNoFableRowLeavesTheWindowEmptyAndTheHeaderIsCaseInsensitive(t *testing.T) {
	noFable := "\n   Current session\n   ████            78% used\n   Resets 1:20pm (Asia/Taipei)\n\n   Current week (all models)\n   ███▌      31% used\n   Resets Sep 11 at 2pm (Asia/Taipei)\n"
	q, ok := ParseClaudeUsage(noFable, atRFC(t, "2026-09-06T10:00:00+08:00"), nil)
	if !ok || q.SevenDay.UsedPct != 31 || q.Fable != nil {
		t.Fatalf("%+v", q)
	}
	loud := "\n   Current session\n   ████            78% used\n   Resets 1:20pm (Asia/Taipei)\n\n   CURRENT WEEK (FABLE)\n   ███▌      39% used\n   Resets Sep 11 at 2pm (Asia/Taipei)\n"
	q, ok = ParseClaudeUsage(loud, atRFC(t, "2026-09-06T10:00:00+08:00"), nil)
	if !ok || q.Fable == nil || q.Fable.UsedPct != 39 {
		t.Fatalf("%+v", q)
	}
}

func TestClaudeResetTimes(t *testing.T) {
	cases := []struct {
		line, now, want string
	}{
		{"Resets 3:00pm (Asia/Taipei)", "2026-09-06T16:00:00+08:00", "2026-09-07T07:00:00.000Z"},
		{"Resets 3:00pm (Asia/Taipei)", "2026-09-06T10:00:00+08:00", "2026-09-06T07:00:00.000Z"},
		{"Resets 1:30am (America/New_York)", "2026-11-01T05:00:00Z", "2026-11-01T05:30:00.000Z"},
		{"Resets 1:30am (America/New_York)", "2026-11-01T06:15:00Z", "2026-11-01T06:30:00.000Z"},
		{"Resets 1:30am (America/New_York)", "2026-11-01T06:45:00Z", "2026-11-02T06:30:00.000Z"},
		{"Resets 1:30am (America/New_York)", "2026-11-01T08:00:00Z", "2026-11-02T06:30:00.000Z"},
		{"Resets 1:30am (America/New_York)", "2026-03-08T07:00:00Z", "2026-03-09T05:30:00.000Z"},
		{"Resets Dec 31 at 11pm (Asia/Taipei)", "2027-01-01T00:30:00+08:00", "2026-12-31T15:00:00.000Z"},
		{"Resets Sep 11 at 2pm (Asia/Taipei)", "2026-09-06T10:00:00+08:00", "2026-09-11T06:00:00.000Z"},
		{"Resets 3:00pm (America/New_York)", "2026-09-06T10:00:00+08:00", "2026-09-06T19:00:00.000Z"},
		{"Resets Mar 9 at 2:30am (America/New_York)", "2026-03-08T12:00:00-04:00", "2026-03-09T06:30:00.000Z"},
		{"Resets 12am (Asia/Taipei)", "2026-09-06T10:00:00+08:00", "2026-09-06T16:00:00.000Z"},
	}
	for _, c := range cases {
		got, ok := ParseClaudeReset(c.line, atRFC(t, c.now))
		if !ok || got != c.want {
			t.Errorf("%s @ %s = %q %v, want %s", c.line, c.now, got, ok, c.want)
		}
	}
	for _, c := range []struct{ line, now string }{
		{"Resets 2:30am (America/New_York)", "2026-03-08T07:00:00Z"},
		{"Resets 3:00pm (Mars/OlympusMons)", "2026-09-06T10:00:00+08:00"},
		{"Resets 3:00pm", "2026-09-06T10:00:00+08:00"},
		{"Resets 3:00pm (Local)", "2026-09-06T10:00:00+08:00"},
		{"Resets 3:00pm ()", "2026-09-06T10:00:00+08:00"},
	} {
		if got, ok := ParseClaudeReset(c.line, atRFC(t, c.now)); ok {
			t.Errorf("%s = %q, want none", c.line, got)
		}
	}
	if r, ok := ParseClaudeReset("Resets Mar 8 at 2:30am (America/New_York)", atRFC(t, "2026-03-07T10:00:00-05:00")); ok && !strings.HasPrefix(r, "2026-03-08") {
		t.Errorf("dst gap moved to %s", r)
	}
}

func TestLoadingAndLoggedOutScreensAreNotAQuota(t *testing.T) {
	for _, s := range []string{"Settings  Status   Config   Usage\n  Loading…", "Total cost:            $0.0000\nTotal duration (API):  0s\nUsage: 0 input, 0 output\n"} {
		if _, ok := ParseClaudeUsage(s, time.Now(), nil); ok {
			t.Fatalf("%q is not a quota", s)
		}
	}
}

func TestPlainTextUsageParses(t *testing.T) {
	q, ok := ParseClaudeUsage(claudePlain, atRFC(t, "2026-09-07T12:00:00+08:00"), sp("cc1"))
	if !ok || q.FiveHour.UsedPct != 47 || q.SevenDay.UsedPct != 15 || q.Fable.UsedPct != 23 || *q.Account != "cc1" {
		t.Fatalf("%+v", q)
	}
	if !strings.HasPrefix(windowReset(q.FiveHour), "2026-09-07") || !strings.HasPrefix(windowReset(q.SevenDay), "2026-09-14") || !strings.HasPrefix(windowReset(q.Fable), "2026-09-14") {
		t.Fatal(windowReset(q.FiveHour), windowReset(q.SevenDay), windowReset(q.Fable))
	}
}

func TestOnlyTheLastRunOnScreenCounts(t *testing.T) {
	screen := ClaudeAuthBegin + "\nzsh: no such file or directory\n" + ClaudeAuthEnd + "\nzsh: no such file or directory\n" + ClaudeUsageDone + "127\n" +
		ClaudeAuthBegin + "\n{\"loggedIn\":true}\n" + ClaudeAuthEnd + "\n" + claudePlain + "\n" + ClaudeUsageDone + "0\n"
	auth, usage, ok := SplitClaudeProbeOutput(screen)
	if !ok || !strings.Contains(auth, "loggedIn") || strings.Contains(auth, "no such file") {
		t.Fatalf("%q", auth)
	}
	q, ok := ParseClaudeUsage(usage, atRFC(t, "2026-09-07T12:00:00+08:00"), nil)
	if !ok || q.Fable.UsedPct != 23 {
		t.Fatalf("%+v", q)
	}
}

func TestAnUnfinishedRunHasNoAnswerYetUnlessTheStructuredLineIsComplete(t *testing.T) {
	if _, _, ok := SplitClaudeProbeOutput(ClaudeAuthBegin + "\n{\"loggedIn\":true}\n" + ClaudeAuthEnd + "\nCurrent session: 47% used\n"); ok {
		t.Fatal("unfinished text run")
	}
	line := `{"usage_report":{"rate_limits":{"limits":[{"kind":"session","percent":30,"resets_at":"2026-09-15T23:50:00.594923+00:00"},{"kind":"weekly_all","percent":66,"resets_at":"2026-09-21T04:00:00.594948+00:00"}]}}}`
	auth, usage, ok := SplitClaudeProbeOutput(ClaudeAuthBegin + "\n{\"loggedIn\":true}\n" + ClaudeAuthEnd + "\n" + line + "\n")
	if !ok || !strings.Contains(auth, "loggedIn") {
		t.Fatal("complete line counts")
	}
	if q, ok := ParseClaudeUsageReport(usage, sp("cc1")); !ok || q.FiveHour.UsedPct != 30 || q.SevenDay.UsedPct != 66 {
		t.Fatalf("%+v", q)
	}
	if _, _, ok := SplitClaudeProbeOutput(ClaudeAuthBegin + "\n{\"loggedIn\":true}\n" + ClaudeAuthEnd + "\n" + line[:len(line)/2] + "\n"); ok {
		t.Fatal("truncated json")
	}
}

func TestTheFastModeCreditNoticeDoesNotDisturbTheUsageScreen(t *testing.T) {
	screen := strings.Replace(claudeScreen, "Current session\n", "Current session\n   Fast mode draws from usage credits, even if your plan has usage left.\n", 1)
	q, ok := ParseClaudeUsage(screen, atRFC(t, "2026-09-11T00:00:00+08:00"), nil)
	if !ok || q.FiveHour.UsedPct != 78 || q.SevenDay.UsedPct != 31 || q.Fable.UsedPct != 39 {
		t.Fatalf("%+v ok=%v", q, ok)
	}
	only := "Fast mode is on and draws from usage credits\n"
	if _, ok := ParseClaudeUsage(only, atRFC(t, "2026-09-11T00:00:00+08:00"), nil); ok {
		t.Fatal("the notice alone reads as a usage report")
	}
}
