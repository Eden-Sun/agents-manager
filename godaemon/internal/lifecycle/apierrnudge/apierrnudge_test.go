package apierrnudge

import (
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

func TestOnlyTransientErrorsCount(t *testing.T) {
	for _, l := range []string{
		"API Error: Connection lost mid-response. Please try again.",
		"API Error: Connection error.",
		`API Error: 529 {"type":"error","error":{"type":"overloaded_error","message":"Overloaded"}}`,
		"API Error: Overloaded",
		"API Error: 500 Internal server error",
		"API Error: 502 Bad Gateway",
		"API Error: 503 Service Unavailable",
		"API Error: 504 Gateway Timeout",
		"API Error: Request timed out.",
		"API Error: read ECONNRESET",
		"API Error: timeout of 600000ms exceeded",
	} {
		if !IsTransient(l) {
			t.Error(l)
		}
	}
	for _, l := range []string{
		"You've reached your Fable limit. Run /usage-credits to continue.",
		"You've hit your session limit · resets 3pm",
		"模型目前滿載，請換模型或稍後再試（Selected model is at capacity. Please try a different model.）",
		"OpenAI 資安過濾擋掉了這次回覆，請改寫請求、避開觸發的內容後重送（This content can’t be shown）",
		`API Error: 400 {"type":"error","error":{"type":"invalid_request_error","message":"bad"}}`,
		"API Error: 401 authentication_error",
		"API Error: 403 Forbidden",
		"API Error: 429 rate limit",
		"API Error: 404 not_found_error",
		"API Error: 15032 something",
		"",
	} {
		if IsTransient(l) {
			t.Error(l)
		}
	}
}

func TestSummaryIsTrimmed(t *testing.T) {
	if got := Summary("⏺ API Error: Connection lost"); got != "API Error: Connection lost" {
		t.Fatal(got)
	}
	if got := Summary(strings.Repeat("x", 200)); utf8.RuneCountInString(got) != 80 {
		t.Fatal(len(got))
	}
}

func TestANudgeTurnCutShortIsNotNudgedAgainAndATurnIsArmedOnce(t *testing.T) {
	s := New()
	crid := CRIDPrefix + "t0"
	if s.Arm("b", "r", "t1", &crid, "API Error: Connection lost", time.Now()) != ArmSelfCut {
		t.Fatal("the nudge's own turn must not be nudged")
	}
	if s.Arm("b", "r", "t2", nil, "⏺ API Error: Connection lost", time.Now()) != ArmArmed || !s.StillArmed("b", "t2") {
		t.Fatal("a fresh transient error arms")
	}
	if s.Arm("b", "r", "t2", nil, "API Error: Connection lost", time.Now()) != ArmSkipped {
		t.Fatal("the same turn is armed only once")
	}
	s.Cancel("b")
	if s.StillArmed("b", "t2") {
		t.Fatal("cancel disarms")
	}
}

func TestANewUserTurnInTheWindowCancelsTheNudge(t *testing.T) {
	at := time.Now()
	a := Armed{RunID: "r", TurnID: "t1", At: at}
	errLine := "API Error: Connection lost"
	run := &RunView{ID: "r", State: "running", AgentStatus: "idle", TurnError: &errLine}
	last := "t1"
	if err := Verdict(a, VerdictInput{Run: run, LastTurnID: &last}); err != nil {
		t.Fatal(err)
	}
	newer := "t2"
	if err := Verdict(a, VerdictInput{Run: run, LastTurnID: &newer}); err == nil || err.Error() != "a new turn was sent meanwhile" {
		t.Fatal(err)
	}
	if err := Verdict(a, VerdictInput{Run: run, LastTurnID: &last, Queued: 1}); err == nil || err.Error() != "a prompt is queued" {
		t.Fatal(err)
	}
	hold := at.Add(time.Second)
	if err := Verdict(a, VerdictInput{Run: run, LastTurnID: &last, HoldAt: &hold}); err == nil || err.Error() != "the user interrupted" {
		t.Fatal(err)
	}
}

func TestPendingCaptureIsOnlyClearedForItsOwnRun(t *testing.T) {
	s := New()
	s.MarkPending("b", "r1")
	s.ClearPending("b", "r0")
	if !s.StillPending("b", "r1") {
		t.Fatal("another run's clear must not drop the pending capture")
	}
	s.RetainBots([]string{"other"})
	if _, ok := s.PendingCapture("b"); ok {
		t.Fatal("a deleted bot's state is dropped")
	}
}

func TestTheCaptureDelaysAndTheWaitMatchRust(t *testing.T) {
	if CaptureDelays != [4]time.Duration{time.Second, 2 * time.Second, 4 * time.Second, 8 * time.Second} || Wait != 30*time.Second {
		t.Fatal(CaptureDelays, Wait)
	}
}

func TestACodeCountsOnlyWhenNoDigitTouchesIt(t *testing.T) {
	cases := map[string]bool{
		"500":         true,
		"x500":        true,
		"/500:":       true,
		"a500b":       true,
		"1500 500":    true,
		"1500":        false,
		"0500":        false,
		"9500":        false,
		"x1500":       false,
		"5000":        false,
		"5009":        false,
		"500０":        true,
		"":            false,
		"no code":     false,
		"中500文":       true,
		"2026 15009 ": false,
	}
	for s, want := range cases {
		if got := hasCode(s, "500"); got != want {
			t.Errorf("hasCode(%q) = %v", s, got)
		}
	}
}

func TestTransientNeedsAnAPIErrorWithoutAClientSideCause(t *testing.T) {
	for l, want := range map[string]bool{
		"API Error: 400 timeout":                                   false,
		"API Error: 499 connection lost":                           false,
		"API Error: 418 I'm a teapot":                              false,
		"API Error: 500 connection lost":                           true,
		"API Error: 399 connection lost":                           true,
		"API Error: 4000 connection lost":                          true,
		"OpenAI 資安過濾擋掉了這次回覆 timeout":                               false,
		"API Error: This content can’t be shown, connection error": false,
		"API Error: This content can't be shown, overloaded":       false,
		"API Error: socket hang up":                                true,
		"API Error: ETIMEDOUT":                                     true,
		"API Error: something odd":                                 false,
	} {
		if got := IsTransient(l); got != want {
			t.Errorf("IsTransient(%q) = %v", l, got)
		}
	}
}

func TestSummaryKeepsEightyCharactersExactly(t *testing.T) {
	if got := Summary(strings.Repeat("字", 81)); utf8.RuneCountInString(got) != 80 {
		t.Fatal(utf8.RuneCountInString(got))
	}
	if got := Summary(strings.Repeat("字", 80)); utf8.RuneCountInString(got) != 80 {
		t.Fatal(utf8.RuneCountInString(got))
	}
	if got := Summary("  ⏺● API Error  "); got != "API Error" {
		t.Fatalf("%q", got)
	}
}

func TestVerdictNamesWhyANudgeIsCancelled(t *testing.T) {
	at := time.Unix(100, 0)
	a := Armed{RunID: "r", TurnID: "t1", At: at}
	errLine := "API Error: Connection lost"
	blank := "  "
	last, other := "t1", "t2"
	idle := func() *RunView { return &RunView{ID: "r", State: "running", AgentStatus: "idle", TurnError: &errLine} }
	with := func(f func(*RunView)) *RunView { r := idle(); f(r); return r }
	later, earlier := at, at.Add(-time.Nanosecond)
	cases := []struct {
		in   VerdictInput
		want string
	}{
		{VerdictInput{LastTurnID: &last}, "no active run"},
		{VerdictInput{Run: with(func(r *RunView) { r.ID = "r2" }), LastTurnID: &last}, "the run changed"},
		{VerdictInput{Run: with(func(r *RunView) { r.State = "stopping" }), LastTurnID: &last}, "the run changed"},
		{VerdictInput{Run: with(func(r *RunView) { r.AgentStatus = "working" }), LastTurnID: &last}, "the bot is not idle"},
		{VerdictInput{Run: with(func(r *RunView) { r.TurnError = nil }), LastTurnID: &last}, "the error was cleared (a new turn started)"},
		{VerdictInput{Run: with(func(r *RunView) { r.TurnError = &blank }), LastTurnID: &last}, "the error was cleared (a new turn started)"},
		{VerdictInput{Run: idle(), HoldAt: &later, LastTurnID: &last}, "the user interrupted"},
		{VerdictInput{Run: idle(), InFlight: true, LastTurnID: &last}, "a turn is in flight"},
		{VerdictInput{Run: idle(), Queued: 1, LastTurnID: &last}, "a prompt is queued"},
		{VerdictInput{Run: idle(), LastTurnID: &other}, "a new turn was sent meanwhile"},
		{VerdictInput{Run: idle()}, "a new turn was sent meanwhile"},
		{VerdictInput{Run: idle(), HoldAt: &earlier, LastTurnID: &last}, ""},
	}
	for i, c := range cases {
		err := Verdict(a, c.in)
		got := ""
		if err != nil {
			got = err.Error()
		}
		if got != c.want {
			t.Errorf("case %d: %q, want %q", i, got, c.want)
		}
	}
}

func TestStateLookupsMatchTheirOwnRunAndTurn(t *testing.T) {
	s := New()
	s.MarkPending("b", "r1")
	if s.StillPending("b", "r2") || s.StillPending("c", "r1") || !s.StillPending("b", "r1") {
		t.Fatal("pending is per bot and run")
	}
	s.Arm("b", "r1", "t1", nil, "API Error: Connection lost", time.Unix(1, 0))
	if s.StillArmed("b", "t2") || s.StillArmed("c", "t1") || !s.StillArmed("b", "t1") {
		t.Fatal("armed is per bot and turn")
	}
	a, ok := s.Take("b")
	if !ok || a.RunID != "r1" || a.TurnID != "t1" || a.Reason != "API Error: Connection lost" || !a.At.Equal(time.Unix(1, 0)) {
		t.Fatalf("%+v %v", a, ok)
	}
	if _, ok := s.Take("b"); ok {
		t.Fatal("take empties the slot")
	}
}

func TestRetainBotsKeepsLiveBotsAndDropsTheRest(t *testing.T) {
	s := New()
	for _, b := range []string{"live", "gone"} {
		s.MarkPending(b, "r")
		s.Arm(b, "r", "t", nil, "API Error: Connection lost", time.Unix(1, 0))
	}
	s.RetainBots([]string{"live"})
	if !s.StillPending("live", "r") || !s.StillArmed("live", "t") {
		t.Fatal("a live bot keeps its state")
	}
	if s.StillPending("gone", "r") || s.StillArmed("gone", "t") {
		t.Fatal("a removed bot loses its state")
	}
	if s.Arm("gone", "r", "t", nil, "API Error: Connection lost", time.Unix(1, 0)) != ArmArmed {
		t.Fatal("a removed bot's handled turn is forgotten too")
	}
}
