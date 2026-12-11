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
