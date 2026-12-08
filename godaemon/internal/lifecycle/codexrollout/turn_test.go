package codexrollout

import (
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/rstime"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/serdejson"
)

func turnTestEvent(tSuffix, kind string, id *string) string {
	var idVal any
	if id != nil {
		idVal = *id
	}
	s, err := serdejson.MarshalString(map[string]any{
		"type":      "event_msg",
		"timestamp": "2026-10-25T10:" + tSuffix + "Z",
		"payload": map[string]any{
			"type":               kind,
			"turn_id":            idVal,
			"last_agent_message": "完整答案",
		},
	})
	if err != nil {
		panic(err)
	}
	return s
}

func turnTestUser(tSuffix, text string) string {
	s, err := serdejson.MarshalString(map[string]any{
		"type":      "response_item",
		"timestamp": "2026-10-25T10:" + tSuffix + "Z",
		"payload": map[string]any{
			"type": "message",
			"role": "user",
			"content": []any{
				map[string]any{"type": "input_text", "text": text},
			},
		},
	})
	if err != nil {
		panic(err)
	}
	return s
}

func strPtr(s string) *string { return &s }

func recoverReply(logStr, prompt string) (string, bool) {
	return CodexReplyForTurn(logStr, []string{prompt}, "2026-10-25T10:00:00Z")
}

func TestSteeringInsideOneNativeTaskKeepsTheCompleteReply(t *testing.T) {
	l := strings.Join([]string{
		turnTestEvent("01:00", "task_started", strPtr("a")),
		turnTestUser("01:01", "原問題"),
		turnTestUser("01:02", "追加指示"),
		turnTestEvent("01:03", "task_complete", strPtr("a")),
	}, "\n")
	got, ok := recoverReply(l, "原問題")
	if !ok || got != "完整答案" {
		t.Fatalf("got %q,%v want 完整答案,true", got, ok)
	}
}

func TestNextNativeTaskDoesNotInvalidateAnAlreadyProvenReply(t *testing.T) {
	l := strings.Join([]string{
		turnTestEvent("01:00", "task_started", strPtr("a")),
		turnTestUser("01:01", "原問題"),
		turnTestEvent("01:03", "task_complete", strPtr("a")),
		turnTestEvent("01:04", "task_started", strPtr("b")),
		turnTestUser("01:05", "下一題"),
	}, "\n")
	if got, ok := recoverReply(l, "原問題"); !ok || got != "完整答案" {
		t.Fatalf("got %q,%v want 完整答案,true", got, ok)
	}
	if _, ok := recoverReply(l, "下一題"); ok {
		t.Fatal("expected next turn to have no reply")
	}
	if _, ok := CodexLatestReplySince(l, "2026-10-25T10:00:00Z"); ok {
		t.Fatal("expected latest reply to be none")
	}
}

func TestANewTaskOrAbortBeforeCompletionRejectsTheOldReply(t *testing.T) {
	for _, boundary := range []string{
		turnTestEvent("01:02", "task_started", strPtr("b")),
		turnTestEvent("01:02", "task_aborted", strPtr("a")),
	} {
		l := strings.Join([]string{
			turnTestEvent("01:00", "task_started", strPtr("a")),
			turnTestUser("01:01", "原問題"),
			boundary,
			turnTestEvent("01:03", "task_complete", strPtr("a")),
		}, "\n")
		if _, ok := recoverReply(l, "原問題"); ok {
			t.Fatalf("expected none for boundary %s", boundary)
		}
	}
}

func TestMissingMismatchedOrBlankNativeIDsDoNotRelaxTheGuard(t *testing.T) {
	cases := [][2]*string{
		{nil, strPtr("a")},
		{strPtr("a"), nil},
		{strPtr("a"), strPtr("b")},
		{strPtr(""), strPtr("")},
	}
	for _, c := range cases {
		l := strings.Join([]string{
			turnTestEvent("01:00", "task_started", c[0]),
			turnTestUser("01:01", "原問題"),
			turnTestUser("01:02", "追加"),
			turnTestEvent("01:03", "task_complete", c[1]),
		}, "\n")
		if _, ok := recoverReply(l, "原問題"); ok {
			t.Fatalf("expected none for %v/%v", c[0], c[1])
		}
	}
}

func TestTaskCompleteWithNullMessageYieldsNativeEmptyOutcome(t *testing.T) {
	completeNull, err := serdejson.MarshalString(map[string]any{
		"type":      "event_msg",
		"timestamp": "2026-10-25T10:01:03Z",
		"payload": map[string]any{
			"type":               "task_complete",
			"turn_id":            "turn-null-msg",
			"last_agent_message": nil,
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	l := strings.Join([]string{
		turnTestEvent("01:00", "task_started", strPtr("turn-null-msg")),
		turnTestUser("01:01", "不需回覆通知"),
		completeNull,
	}, "\n")
	lines := splitLines(l)
	since, ok := rstime.ParseRFC3339("2026-10-25T10:00:00Z")
	if !ok {
		t.Fatal("parse since failed")
	}
	proof := ForPrompt(lines, 1, []string{"不需回覆通知"}, since)
	if proof.Kind != ProofNative || proof.Outcome == nil || proof.Outcome.Kind != NativeOutcomeEmpty || proof.Outcome.NativeID != "turn-null-msg" {
		t.Fatalf("got %+v, want Native(Empty(turn-null-msg))", proof)
	}
	if _, ok := recoverReply(l, "不需回覆通知"); ok {
		t.Fatal("expected CodexReplyForTurn to return false")
	}
}

func TestRepeatedPromptIsAmbiguousUntilTheNewTurnsTimeWindow(t *testing.T) {
	l := strings.Join([]string{
		turnTestEvent("01:00", "task_started", strPtr("a")),
		turnTestUser("01:01", "同文"),
		turnTestUser("01:02", "同文"),
		turnTestEvent("01:03", "task_complete", strPtr("a")),
	}, "\n")
	if _, ok := recoverReply(l, "同文"); ok {
		t.Fatal("expected ambiguous prompt to return false")
	}
	if got, ok := CodexReplyForTurn(l, []string{"同文"}, "2026-10-25T10:01:01.500Z"); !ok || got != "完整答案" {
		t.Fatalf("got %q,%v want 完整答案,true", got, ok)
	}
}

func TestReversedAndMissingTimestampsAreNotNativeProof(t *testing.T) {
	l := strings.Join([]string{
		turnTestEvent("01:00", "task_started", strPtr("a")),
		turnTestUser("01:02", "原問題"),
		turnTestEvent("01:01", "task_complete", strPtr("a")),
	}, "\n")
	if _, ok := recoverReply(l, "原問題"); ok {
		t.Fatal("expected reversed timestamp to fail")
	}
	v, err := serdejson.DecodeAny(turnTestEvent("01:03", "task_complete", strPtr("a")))
	if err != nil {
		t.Fatal(err)
	}
	m := v.(map[string]any)
	delete(m, "timestamp")
	missing, err := serdejson.MarshalString(m)
	if err != nil {
		t.Fatal(err)
	}
	l2 := strings.Join([]string{
		turnTestEvent("01:00", "task_started", strPtr("a")),
		turnTestUser("01:01", "原問題"),
		missing,
	}, "\n")
	if _, ok := recoverReply(l2, "原問題"); ok {
		t.Fatal("expected missing timestamp to fail")
	}
}

func TestNativeHooklessCompletionRequiresTheSameTaskID(t *testing.T) {
	l := strings.Join([]string{
		turnTestEvent("01:00", "task_started", strPtr("a")),
		turnTestUser("01:01", "原問題"),
		turnTestUser("01:02", "追加"),
		turnTestEvent("01:03", "task_complete", strPtr("a")),
	}, "\n")
	if got, ok := CodexLatestReplySince(l, "2026-10-25T10:00:00Z"); !ok || got != "完整答案" {
		t.Fatalf("got %q,%v want 完整答案,true", got, ok)
	}
	l2 := strings.Join([]string{
		turnTestEvent("01:00", "task_started", strPtr("a")),
		turnTestUser("01:01", "原問題"),
		turnTestEvent("01:03", "task_complete", strPtr("b")),
	}, "\n")
	if _, ok := CodexLatestReplySince(l2, "2026-10-25T10:00:00Z"); ok {
		t.Fatal("expected mismatched task id to fail")
	}
}

func TestLaterRepeatedPromptInADifferentTaskStaysIncomplete(t *testing.T) {
	l := strings.Join([]string{
		turnTestEvent("01:00", "task_started", strPtr("a")),
		turnTestUser("01:01", "同文"),
		turnTestEvent("01:03", "task_complete", strPtr("a")),
		turnTestEvent("01:04", "task_started", strPtr("b")),
		turnTestUser("01:05", "同文"),
	}, "\n")
	if _, ok := recoverReply(l, "同文"); ok {
		t.Fatal("expected incomplete later task to return false")
	}
}

func TestALaterCompletedSamePromptCannotStealAnOlderAGMTurn(t *testing.T) {
	l := strings.Join([]string{
		turnTestEvent("01:00", "task_started", strPtr("a")),
		turnTestUser("01:01", "同文"),
		turnTestEvent("01:03", "task_complete", strPtr("a")),
		turnTestEvent("01:04", "task_started", strPtr("b")),
		turnTestUser("01:05", "同文"),
		turnTestEvent("01:06", "task_complete", strPtr("b")),
	}, "\n")
	if _, ok := recoverReply(l, "同文"); ok {
		t.Fatal("expected ambiguous older turn to return false")
	}
	if got, ok := CodexReplyForTurn(l, []string{"同文"}, "2026-10-25T10:01:04Z"); !ok || got != "完整答案" {
		t.Fatalf("got %q,%v want 完整答案,true", got, ok)
	}
}

func TestDifferentSupplementsOwnedByOneAGMTurnAreNotDuplicateSubmissions(t *testing.T) {
	l := strings.Join([]string{
		turnTestEvent("01:00", "task_started", strPtr("a")),
		turnTestUser("01:01", "原問題"),
		turnTestUser("01:02", "追加"),
		turnTestEvent("01:03", "task_complete", strPtr("a")),
	}, "\n")
	if got, ok := CodexReplyForTurn(l, []string{"原問題", "追加"}, "2026-10-25T10:00:00Z"); !ok || got != "完整答案" {
		t.Fatalf("got %q,%v want 完整答案,true", got, ok)
	}
}

func TestMissingStartDoesNotHideALaterNativeReplacement(t *testing.T) {
	l := strings.Join([]string{
		turnTestUser("01:01", "原問題"),
		turnTestEvent("01:02", "task_started", strPtr("b")),
		turnTestEvent("01:03", "task_complete", strPtr("b")),
	}, "\n")
	if _, ok := recoverReply(l, "原問題"); ok {
		t.Fatal("expected none")
	}
}

func TestNativeCompleteWithoutItsStartIsNotLegacyEvidence(t *testing.T) {
	l := strings.Join([]string{
		turnTestUser("01:01", "原問題"),
		turnTestEvent("01:03", "task_complete", strPtr("old")),
	}, "\n")
	if _, ok := recoverReply(l, "原問題"); ok {
		t.Fatal("expected none for prompt")
	}
	if _, ok := CodexLatestReplySince(l, "2026-10-25T10:00:00Z"); ok {
		t.Fatal("expected none for latest")
	}
}

func TestLaterAppendedStartWithAnEarlierTimeCannotValidateACompletion(t *testing.T) {
	l := strings.Join([]string{
		turnTestEvent("01:00", "task_started", strPtr("a")),
		turnTestUser("01:01", "原問題"),
		turnTestEvent("01:03", "task_complete", strPtr("a")),
		turnTestEvent("01:02", "task_started", strPtr("b")),
		turnTestUser("01:04", "別題"),
	}, "\n")
	if _, ok := recoverReply(l, "原問題"); ok {
		t.Fatal("expected none")
	}
}

func TestALaterNativeBoundaryRequiresAValidTimestamp(t *testing.T) {
	v, err := serdejson.DecodeAny(turnTestEvent("01:04", "task_started", strPtr("b")))
	if err != nil {
		t.Fatal(err)
	}
	m := v.(map[string]any)
	delete(m, "timestamp")
	b, err := serdejson.MarshalString(m)
	if err != nil {
		t.Fatal(err)
	}
	l := strings.Join([]string{
		turnTestEvent("01:00", "task_started", strPtr("a")),
		turnTestUser("01:01", "原問題"),
		turnTestEvent("01:03", "task_complete", strPtr("a")),
		b,
	}, "\n")
	if _, ok := recoverReply(l, "原問題"); ok {
		t.Fatal("expected none")
	}
}

func TestUnixCompletionSecondsDoNotEraseMillisecondBoundaries(t *testing.T) {
	since := "2026-10-25T10:01:01.900Z"
	v, err := serdejson.DecodeAny(turnTestEvent("01:02.000", "task_complete", strPtr("a")))
	if err != nil {
		t.Fatal(err)
	}
	m := v.(map[string]any)
	payload := m["payload"].(map[string]any)
	t1, _ := rstime.ParseRFC3339("2026-10-25T10:01:01Z")
	sec1, _ := t1.Split()
	payload["completed_at"] = sec1
	c1, _ := serdejson.MarshalString(m)
	l1 := strings.Join([]string{
		turnTestEvent("01:01.800", "task_started", strPtr("a")),
		turnTestUser("01:01.950", "原問題"),
		c1,
	}, "\n")
	if _, ok := CodexReplyForTurn(l1, []string{"原問題"}, since); ok {
		t.Fatal("expected none before millisecond boundary")
	}
	if _, ok := CodexLatestReplySince(l1, since); ok {
		t.Fatal("expected none for latest before millisecond boundary")
	}

	t2, _ := rstime.ParseRFC3339("2026-10-25T10:01:02Z")
	sec2, _ := t2.Split()
	payload["completed_at"] = sec2
	c2, _ := serdejson.MarshalString(m)
	l2 := strings.Join([]string{
		turnTestEvent("01:01.800", "task_started", strPtr("a")),
		turnTestUser("01:01.950", "原問題"),
		c2,
	}, "\n")
	if got, ok := CodexReplyForTurn(l2, []string{"原問題"}, since); !ok || got != "完整答案" {
		t.Fatalf("got %q,%v want 完整答案,true", got, ok)
	}
	if got, ok := CodexLatestReplySince(l2, since); !ok || got != "完整答案" {
		t.Fatalf("got %q,%v want 完整答案,true", got, ok)
	}
}
