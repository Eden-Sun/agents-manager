package policy

import (
	"strings"
	"testing"
)

func ev(kind string, p map[string]any) InboxEvent {
	return InboxEvent{Kind: kind}
}

func contains(t *testing.T, out, want string) {
	t.Helper()
	if !strings.Contains(out, want) {
		t.Fatalf("want %q in:\n%s", want, out)
	}
}

func notContains(t *testing.T, out, bad string) {
	t.Helper()
	if strings.Contains(out, bad) {
		t.Fatalf("did not want %q in:\n%s", bad, out)
	}
}

func TestApprovalDigestShowsTheRequestReason(t *testing.T) {
	p := map[string]any{"id": "ap1", "requester": "bot-a", "purpose": "restart", "scope": "daemon", "request_reason": "修 #900 要重啟", "requester_unverified": false}
	out := Detail(ev("approval_requested", p), p)
	contains(t, out, "理由：修 #900 要重啟")
	notContains(t, out, "未以 bot token 驗證")
}

func TestApprovalDigestMarksMissingReasonAndUnverifiedRequester(t *testing.T) {
	p := map[string]any{"id": "ap2", "requester": "bot-b", "purpose": "restart", "scope": "daemon", "requester_unverified": true}
	out := Detail(ev("approval_requested", p), p)
	contains(t, out, "理由：（空）")
	contains(t, out, "（申請者未以 bot token 驗證）")
}

func TestMissionPausedDigestNamesTheMission(t *testing.T) {
	p := map[string]any{"mission_id": "01MISSION", "project_id": "p", "reason": "clarify", "detail": "等使用者確認", "note": "任務被暫停：不要再派新交辦"}
	out := Detail(ev("mission_paused", p), p)
	contains(t, out, " mission=01MISSION")
	contains(t, out, "原因：clarify")
	contains(t, out, "備註：任務被暫停")
}

func TestMissionQuestionDigestShowsTheQuestionPastALongMissionText(t *testing.T) {
	p := map[string]any{"mission_id": "m1", "mission_text": strings.Repeat("字", 2000), "question": "標題要不要改？", "asked_by": "executor", "expects": "answer", "status": "open"}
	out := Detail(ev("mission_question", p), p)
	contains(t, out, "問題：標題要不要改？")
	contains(t, out, " mission=m1")
}

func TestMissionAnsweredDigestKeepsTheNextStep(t *testing.T) {
	p := map[string]any{"mission_id": "m1", "answer": "好", "next": map[string]any{"action": "assign", "role": "executor", "hint": "派執行者"}}
	out := Detail(ev("mission_answered", p), p)
	contains(t, out, "回答：好")
	contains(t, out, "下一步：assign（executor）：派執行者")
}

func TestMissionNextDigestDoesNotRepeatTheNextStep(t *testing.T) {
	p := map[string]any{"mission_id": "m1", "action": "next=assign executor", "next": map[string]any{"action": "assign", "role": "executor", "hint": "派執行者"}}
	out := Detail(ev("mission_next", p), p)
	notContains(t, out, "下一步：assign（")
}

func TestEventsWithoutMissionFieldsAreUnchanged(t *testing.T) {
	p := map[string]any{"text": "x"}
	if got, want := Detail(ev("ops_alert", p), p), "\n  內容：x\n"; got != want {
		t.Fatalf("got %q want %q", got, want)
	}
}

func TestLateReplyMark(t *testing.T) {
	if got := LateReplyMark(map[string]any{"late_reply": true, "assignment_status": " completed "}); got != "（回覆晚到：先前那則「沒有留下回覆」的補件，交辦現在是 completed）" {
		t.Fatalf("got %q", got)
	}
	if got := LateReplyMark(map[string]any{"late_reply": true}); got != "（回覆晚到：先前那則「沒有留下回覆」的補件）" {
		t.Fatalf("got %q", got)
	}
	if got := LateReplyMark(map[string]any{"late_reply": "true"}); got != "" {
		t.Fatalf("non-bool late_reply must not mark: %q", got)
	}
}

func TestAssignmentReportKinds(t *testing.T) {
	for _, k := range []string{"assignment_completed", "assignment_failed", "assignment_noticed"} {
		if !IsAssignmentReport(k) {
			t.Fatalf("%s should be a report", k)
		}
	}
	for _, k := range []string{"assignment_undeliverable", "assignment_queued", "bot_request"} {
		if IsAssignmentReport(k) {
			t.Fatalf("%s is not a turn result", k)
		}
	}
}

func TestBotRequestDetailMarksUnverifiedAndQuotedReplies(t *testing.T) {
	p := map[string]any{"from_name": "AGM", "from_bot_id": "b1", "text": "請裁示", "reply_to": "req-9", "quiet_reason": "ack"}
	out := Detail(ev("bot_request", p), p)
	contains(t, out, " from=AGM（b1）（來源未以 bot token 驗證）（回覆 req-9）")
	contains(t, out, "內容：請裁示")
	p2 := map[string]any{"from_name": "x", "from_bot_id": "b2", "sender_verified": true, "quiet_reason": "ack", "text": "t"}
	contains(t, Detail(ev("bot_request", p2), p2), " from=x（b2）（寄件端標 ack）")
}

func TestHealthChangedDetailReadsEachLayer(t *testing.T) {
	p := map[string]any{"status": "ok", "manager_health": map[string]any{"status": "warn"}, "responder_health": map[string]any{}, "system_health": map[string]any{"status": "ok"}}
	contains(t, Detail(ev("health_changed", p), p), " 總體=ok 巡檢=warn 協調者=? 系統=ok\n")
}

func TestIncidentDetailQuotesTheDetailAsCompactJSON(t *testing.T) {
	p := map[string]any{"incident": map[string]any{"id": "i1", "kind": "k", "resource": "r", "severity": "high", "detail": map[string]any{"b": 1, "a": "x"}}}
	contains(t, Detail(ev("incident_opened", p), p), " incident=i1 k／r severity=high\n  內容：{\"a\":\"x\",\"b\":1}\n")
}

func TestSnippetCountsRunesAndMarksEmpty(t *testing.T) {
	if got := Snippet("  ", 5); got != "（空）" {
		t.Fatalf("blank: %q", got)
	}
	if got := Snippet("null", 5); got != "（空）" {
		t.Fatalf("null: %q", got)
	}
	if got := Snippet("一二三四五六", 3); got != "一二三…" {
		t.Fatalf("runes: %q", got)
	}
	if got := Snippet("一二三", 3); got != "一二三" {
		t.Fatalf("exact fit: %q", got)
	}
}

func TestBotAndAssignmentFieldsPrefixTheGenericDetail(t *testing.T) {
	aid, bid := "a1", "b1"
	e := InboxEvent{Kind: "ops_alert", AssignmentID: &aid, BotID: &bid}
	p := map[string]any{"mission_id": "m9", "text": "x"}
	if got, want := Detail(e, p), " assignment=a1 bot=b1 mission=m9\n  內容：x\n"; got != want {
		t.Fatalf("got %q want %q", got, want)
	}
}
