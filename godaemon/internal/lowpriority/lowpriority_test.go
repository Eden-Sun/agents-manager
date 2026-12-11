package lowpriority

import (
	"testing"
	"time"
)

func sp(s string) *string { return &s }

func bp(b bool) *bool { return &b }

func eqReading(a, b Reading) bool {
	if a.Kind != b.Kind || (a.UntilText == nil) != (b.UntilText == nil) {
		return false
	}
	return a.UntilText == nil || *a.UntilText == *b.UntilText
}

func mustScreen(t *testing.T, screen string, want Reading, msg string) {
	t.Helper()
	got, ok := ParseScreen(screen)
	if !ok || !eqReading(got, want) {
		t.Fatalf("%s: %q got %+v %v", msg, screen, got, ok)
	}
}

func TestOnlyClaudeHasTheCommandAndAutoDefaultsToExecutorOnly(t *testing.T) {
	if c, ok := CommandFor("claude"); !ok || c != "/low-priority" {
		t.Fatal(c)
	}
	for _, k := range []string{"codex", "agy"} {
		if _, ok := CommandFor(k); ok {
			t.Fatal(k)
		}
	}
	if !DefaultAuto(sp("executor")) {
		t.Fatal("executor")
	}
	for _, role := range []*string{sp("manager"), sp("advisor"), sp("specialist"), nil} {
		if DefaultAuto(role) {
			t.Fatalf("%v 預設關", role)
		}
	}
	if !AutoEnabled(bp(true), sp("manager")) {
		t.Fatal("設定有寫就以設定為準")
	}
	if AutoEnabled(bp(false), sp("executor")) {
		t.Fatal("false")
	}
	if !AutoEnabled(nil, sp("executor")) {
		t.Fatal("default")
	}
}

func TestScreenStringsMapToReadingsAndTheLastLineWins(t *testing.T) {
	mustScreen(t, "  Lower priority until 3:40 PM  ", Reading{Kind: Active, UntilText: sp("3:40 PM")}, "until")
	mustScreen(t, "Continuing now at lower priority", Reading{Kind: Active}, "continuing")
	mustScreen(t, "Working at lower priority · waiting for capacity", Reading{Kind: Waiting}, "waiting")
	mustScreen(t, "You've used this week's lower-priority allowance", Reading{Kind: Exhausted}, "exhausted")
	mustScreen(t, "Lower priority until 3:40 PM\n› \nYou've used this week's lower-priority allowance", Reading{Kind: Exhausted}, "較新的在後面")
	if _, ok := ParseScreen("› 寫一段程式\n  ? for shortcuts"); ok {
		t.Fatal("none")
	}
	if _, ok := ParseScreen("Lower priority"); ok {
		t.Fatal("沒有 until 的半句不判")
	}
}

func TestTheToggleFollowsTheStateAndExpiresWithTheWindow(t *testing.T) {
	now := "2026-12-05T10:00:00Z"
	if ActionFor(State{}, now) != Start {
		t.Fatal("start")
	}
	on := State{Active: true, Until: sp("2026-12-05T12:00:00Z")}
	if ActionFor(on, now) != Stop {
		t.Fatal("stop")
	}
	if ActionFor(on, "2026-12-05T13:00:00Z") != Start {
		t.Fatal("5 小時窗過了就回正常，再按是開始")
	}
	if ActionFor(State{Active: true}, now) != Stop {
		t.Fatal("open ended")
	}
}

func TestAutoSendsOnlyOnAFiveHourHitWhileIdleAndEnabled(t *testing.T) {
	now := "2026-12-05T10:00:00Z"
	idle := State{}
	if !ShouldAutoSend(true, idle, now, sp("five_hour")) {
		t.Fatal("five hour")
	}
	if ShouldAutoSend(true, idle, now, sp("seven_day")) {
		t.Fatal("7 天撞限不自動送")
	}
	if ShouldAutoSend(true, idle, now, nil) {
		t.Fatal("nil")
	}
	if ShouldAutoSend(false, idle, now, sp("five_hour")) {
		t.Fatal("開關關著")
	}
	if ShouldAutoSend(true, State{Exhausted: true}, now, sp("five_hour")) {
		t.Fatal("本週額度用完不再送")
	}
	if ShouldAutoSend(true, State{Active: true, Until: sp("2026-12-05T12:00:00Z")}, now, sp("five_hour")) {
		t.Fatal("已經在低優先權中就不再送")
	}
}

func utc(s string) time.Time {
	t, err := time.Parse(time.RFC3339, s)
	if err != nil {
		panic(err)
	}
	return t
}

func TestStateTransitionsAndTheDispatchGate(t *testing.T) {
	bot := "am-lp-test-transitions"
	nowS := "2026-12-05T10:00:00Z"
	now := utc(nowS)
	if LetsThrough(bot, sp("five_hour"), nowS) {
		t.Fatal("before")
	}
	MarkStarted(bot, sp("2026-12-05T12:00:00Z"), now)
	if !LetsThrough(bot, sp("five_hour"), nowS) {
		t.Fatal("低優先權中放行五小時撞限")
	}
	if LetsThrough(bot, sp("seven_day"), nowS) {
		t.Fatal("七天撞限照擋")
	}
	Observe(bot, Reading{Kind: Waiting}, nil, now)
	if !StateOf(bot).Waiting || !LetsThrough(bot, sp("five_hour"), nowS) {
		t.Fatal("waiting")
	}
	Observe(bot, Reading{Kind: Exhausted}, nil, now)
	if st := StateOf(bot); !st.Exhausted || st.Active || LetsThrough(bot, sp("five_hour"), nowS) {
		t.Fatal("exhausted")
	}
	Observe(bot, Reading{Kind: Active}, sp("2026-12-05T12:30:00Z"), now)
	if u := StateOf(bot).Until; u == nil || *u != "2026-12-05T12:30:00Z" {
		t.Fatal(u)
	}
	MarkStopped(bot)
	if StateOf(bot).Active || LetsThrough(bot, sp("five_hour"), nowS) {
		t.Fatal("stopped")
	}
}

func TestTheSpecStringsAreReadFromAScreenFixture(t *testing.T) {
	fixtures := []struct {
		line string
		want Reading
	}{
		{"Lower priority until 3:40 PM", Reading{Kind: Active, UntilText: sp("3:40 PM")}},
		{"Continuing now at lower priority", Reading{Kind: Active}},
		{"Working at lower priority · waiting for capacity", Reading{Kind: Waiting}},
		{"You've used this week's lower-priority allowance", Reading{Kind: Exhausted}},
		{"Lower-priority mode is back on", Reading{Kind: Active}},
	}
	for _, f := range fixtures {
		mustScreen(t, "⏺ earlier answer\n\n> \n"+f.line+"\n  ? for shortcuts\n", f.want, f.line)
	}
}

func TestAScreenReadRebuildsTheStateWithNoPriorPress(t *testing.T) {
	bot := "am-lp-test-screen-rebuild"
	now := utc("2026-12-05T10:00:00Z")
	r, ok := ObserveScreen(bot, "⏺ hi\nLower priority until 3:40 PM\n", now)
	if !ok || !eqReading(r, Reading{Kind: Active, UntilText: sp("3:40 PM")}) {
		t.Fatal(r)
	}
	st := StateOf(bot)
	if !st.Active || !st.ActiveAt("2026-12-05T10:00:00.000Z") {
		t.Fatal("active")
	}
	if st.Until == nil {
		t.Fatal("畫面的時間換成 UTC 存著")
	}
	ObserveScreen(bot, "You've used this week's lower-priority allowance", now)
	if st := StateOf(bot); !st.Exhausted || st.Active {
		t.Fatal("exhausted")
	}
	if _, ok := ObserveScreen(bot, "› 寫一段程式\n  ? for shortcuts", now); ok {
		t.Fatal("沒有低優先權字樣就不動狀態")
	}
	if !StateOf(bot).Exhausted {
		t.Fatal("still exhausted")
	}
}

func TestAnActiveReadingWithoutAnyTimeExpiresWithinOneWindow(t *testing.T) {
	bot := "am-lp-test-window-cap"
	ObserveScreen(bot, "Continuing now at lower priority", utc("2026-12-05T10:00:00Z"))
	u := StateOf(bot).Until
	if u == nil || *u != "2026-12-05T15:00:00.000Z" {
		t.Fatal("一個窗的上限", u)
	}
	if StateOf(bot).ActiveAt("2026-12-05T15:00:01.000Z") {
		t.Fatal("過了一個窗就不算低優先權中")
	}
}

func TestParseUntilReadsClockTimesAsTheNextLocalOccurrence(t *testing.T) {
	now := time.Date(2026, 12, 5, 10, 0, 0, 0, time.Local)
	at := func(t time.Time) string { return *isoAt(t) }
	got, _ := ParseUntil("3:40 PM", now)
	if got == nil || *got != at(time.Date(2026, 12, 5, 15, 40, 0, 0, time.Local)) {
		t.Fatal(got)
	}
	lower, _ := ParseUntil("3:40 pm", now)
	if lower == nil || *lower != *got {
		t.Fatal(lower)
	}
	past := time.Date(2026, 12, 5, 20, 0, 0, 0, time.Local)
	next, _ := ParseUntil("3:40 PM", past)
	if next == nil || *next != at(time.Date(2026, 12, 5, 15, 40, 0, 0, time.Local).Add(24*time.Hour)) {
		t.Fatal("已經過了就是明天", next)
	}
	if _, ok := ParseUntil("12:05 AM", now); !ok {
		t.Fatal("12:05 AM")
	}
	for _, bad := range []string{"13:00 PM", "3:61 PM", "soon", ""} {
		if _, ok := ParseUntil(bad, now); ok {
			t.Fatal(bad)
		}
	}
}

func TestParseUntilFollowsDaylightSavingLikeChronoEarliest(t *testing.T) {
	ny, err := time.LoadLocation("America/New_York")
	if err != nil {
		t.Skip(err)
	}
	springNow := time.Date(2026, 3, 8, 0, 30, 0, 0, ny)
	if got, ok := parseUntilIn("2:30", springNow, ny); ok || got != nil {
		t.Fatalf("a wall time skipped by the spring change has no deadline: %v", got)
	}
	if got, ok := parseUntilIn("3:30", springNow, ny); !ok || *got != "2026-03-08T07:30:00.000Z" {
		t.Fatalf("after the gap = %v", got)
	}
	fallNow := time.Date(2026, 11, 1, 0, 0, 0, 0, ny)
	if got, ok := parseUntilIn("1:30 AM", fallNow, ny); !ok || *got != "2026-11-01T05:30:00.000Z" {
		t.Fatalf("a repeated wall time takes the earlier instant (EDT): %v", got)
	}
}
