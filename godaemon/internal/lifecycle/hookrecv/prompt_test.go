package hookrecv

import (
	"strings"
	"testing"
)

func TestAnswersAnotherPromptNeedsBothTexts(t *testing.T) {
	if answersAnotherPrompt(ptr("跑一次測試"), nil) || answersAnotherPrompt(nil, ptr("x")) || !answersAnotherPrompt(ptr("跑一次測試"), ptr("算了")) {
		t.Fatal("answersAnotherPrompt")
	}
}

func TestOnlyRecordedSupplementsCountAsTheTurnsPrompt(t *testing.T) {
	sent := []string{"跑一次測試"}
	if !answersNoneOf(sent, ptr("順便把 log 也貼上來")) || answersNoneOf(sent, ptr("跑一次測試")) || answersNoneOf(nil, ptr("x")) || answersNoneOf(sent, nil) {
		t.Fatal("answersNoneOf")
	}
}

func TestHookUserDedupsAgainstTheScrapedEcho(t *testing.T) {
	full := "Reply with exactly MERGED-OK"
	for _, have := range []string{full, "Reply with\n  exactly MERGED-OK", "Reply with exactly MER"} {
		if hookUserIsNew([]string{have}, full) {
			t.Fatal(have)
		}
	}
}

func TestHookPromptIdentityKeepsWordBoundariesAndRejectsWeakOverlap(t *testing.T) {
	for _, c := range [][2]string{{"echo a b", "echo ab"}, {"echo ab", "echo a b"}, {"echo a much longer instruction", "echo a"}} {
		if !answersAnotherPrompt(&c[0], &c[1]) || !hookUserIsNew([]string{c[0]}, c[1]) {
			t.Fatal(c)
		}
	}
}

func TestHookPromptIdentityAcceptsWrappingAndRepeatedWhitespace(t *testing.T) {
	if answersAnotherPrompt(ptr("Reply with exactly MERGED-OK"), ptr("Reply with\n  exactly   MERGED-OK")) ||
		hookUserIsNew([]string{"Reply with\n  exactly   MERGED-OK"}, "Reply with exactly MERGED-OK") ||
		answersAnotherPrompt(ptr("Reply with exactly MERGED-OK"), ptr("Reply with exactly MER")) {
		t.Fatal("whitespace")
	}
}

func TestAPromptWithALiteralTabAlsoMatchesItsTablessEcho(t *testing.T) {
	if answersAnotherPrompt(ptr("make\ttarget"), ptr("maketarget")) {
		t.Fatal("tab")
	}
}

func TestHookUserIsStoredWhenItIsNotTheEcho(t *testing.T) {
	if !hookUserIsNew(nil, "Reply with exactly MERGED-OK") || !hookUserIsNew([]string{"echo 1"}, "echo 2") ||
		hookUserIsNew([]string{"echo 1"}, "echo 1") || hookUserIsNew(nil, "   ") {
		t.Fatal("hookUserIsNew")
	}
}

func TestResendStaleness(t *testing.T) {
	const said, answered = "現在部 demo", "2026-11-22T01:21:40.000Z"
	stale := func(resent string, started *string) bool { return isStaleResend(said, ptr(answered), resent, started) }
	for _, c := range []struct {
		name    string
		resent  string
		started *string
		want    bool
	}{
		{"from before the answer", said, ptr("2026-11-22T01:21:00.000Z"), true},
		{"after the answer", said, ptr("2026-11-22T01:30:00.000Z"), false},
		{"inside the skew", said, ptr("2026-11-22T01:21:39.000Z"), false},
		{"outside the skew", said, ptr("2026-11-22T01:21:37.000Z"), true},
		{"no starter time", said, nil, true},
		{"no starter time, other text", "另一句新的話", nil, false},
		{"other text", "另一句新的話", ptr("2026-11-22T01:21:00.000Z"), false},
	} {
		if stale(c.resent, c.started) != c.want {
			t.Error(c.name)
		}
	}
	if isStaleResend(said, nil, said, ptr(answered)) {
		t.Error("no completion time")
	}
}

func TestAGrokReplyThatOnlyMentionsUsageLimitIsNotAFailure(t *testing.T) {
	for _, reply := range []string{"To check your usage limit, run /usage.\nThe usage limit resets weekly.", "Your usage limit documentation is in the docs folder."} {
		if grokReplyIsFailure(reply) {
			t.Fatal(reply)
		}
	}
}

func TestAGrokReplyWithARealLimitBannerIsAFailure(t *testing.T) {
	for _, reply := range []string{
		"Summary of the run.\n⏺ You've reached your usage limit. Try again at 6:43 PM.\n",
		"ERROR: You've hit your usage limit. Upgrade to Pro, or try again at Aug 8th, 2025 1:47 PM.",
		"ok\n┃  You hit your weekly limit.",
		"  API Error: 500",
	} {
		if !grokReplyIsFailure(reply) {
			t.Fatal(reply)
		}
	}
	if answeredStatus("in_flight") || !answeredStatus("completed_fallback") || !answeredStatus("failed") {
		t.Fatal("answeredStatus")
	}
}

const guardLine = killGuardUnavailableMsg

func rolloutRow(turn, kind, call, fields string) string {
	return `{"type":"response_item","payload":{"type":"` + kind + `","call_id":"` + call +
		`","internal_chat_message_metadata_passthrough":{"turn_id":"` + turn + `"},` + fields + `}}`
}

func TestCodexPreToolUseFailuresRequireACallInTheSameNativeTurn(t *testing.T) {
	out := `"output":"Command blocked by PreToolUse hook: ` + policyReason + `. Command: fixture command"`
	name := `"name":"exec_command"`
	matched := rolloutRow("target", "function_call_output", "call-a", out)
	rollout := strings.Join([]string{
		rolloutRow("target", "function_call", "call-a", name),
		rolloutRow("other", "function_call", "call-b", name),
		rolloutRow("other", "function_call_output", "call-a", out),
		rolloutRow("target", "function_call_output", "call-b", out),
		matched, matched,
	}, "\n")
	got := scanToolBlocks(rollout, "target")
	want := toolBlock{tool: "exec_command", callID: "call-a", failure: "hook_failed", reason: policyReason}
	if len(got) != 1 || got[0] != want {
		t.Fatalf("%+v", got)
	}
}

func TestCodexPreToolUseReportsGuardUnavailabilityWithoutShellOutput(t *testing.T) {
	failed := "Command blocked by PreToolUse hook: sh: fixture: not found\n" + guardLine + ". Command: private"
	if failure, reason, ok := blockReason(failed); !ok || failure != "guard_unavailable" || reason != guardLine {
		t.Fatal(failure, reason, ok)
	}
	for _, other := range []string{"Command blocked by PreToolUse hook: fixture policy denied. Command: private", "Output:\n" + failed} {
		if _, _, ok := blockReason(other); ok {
			t.Fatal(other)
		}
	}
	tool := "Tool call blocked by PreToolUse hook: " + policyReason + ". Tool: mcp__fixture__lookup"
	if failure, _, ok := blockReason(tool); !ok || failure != "hook_failed" {
		t.Fatal(failure, ok)
	}
}
