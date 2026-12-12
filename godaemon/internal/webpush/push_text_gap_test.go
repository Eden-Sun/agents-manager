package webpush

import (
	"context"
	"testing"
	"time"
)

type fakeBlockedText struct {
	question string
	reason   string
}

func (f fakeBlockedText) PendingQuestionText(context.Context, string) string { return f.question }
func (f fakeBlockedText) BlockedReasonText(context.Context, string) string   { return f.reason }

func blockedStatusEv(botID string) WsEvent {
	return WsEvent{Kind: "bot_status", Data: map[string]any{"bot_id": botID, "run": map[string]any{"agent_status": "blocked"}}}
}

func TestABlockedPushNamesThePendingQuestionFirstAndTheRunReasonOtherwise(t *testing.T) {
	ctx := context.Background()
	const reason = "等待權限確認：Bash"

	withQuestion := newDBHarness(t, func(d *Deps) { d.BlockedText = fakeBlockedText{question: "要繼續嗎？", reason: reason} })
	withQuestion.exec(t, "UPDATE runs SET agent_status='blocked' WHERE id='run-primary'")
	n := NewMainNotifier(withQuestion.clock)
	n.SetSettle(0)
	withQuestion.s.HandleEvent(ctx, n, blockedStatusEv("b-primary"))
	if got := withQuestion.lastPayload(t)["body"]; got != "需要你回應：要繼續嗎？" {
		t.Fatalf("body=%v, want the pending question", got)
	}

	reasonOnly := newDBHarness(t, func(d *Deps) { d.BlockedText = fakeBlockedText{reason: reason} })
	reasonOnly.exec(t, "UPDATE runs SET agent_status='blocked' WHERE id='run-primary'")
	m := NewMainNotifier(reasonOnly.clock)
	m.SetSettle(0)
	reasonOnly.s.HandleEvent(ctx, m, blockedStatusEv("b-primary"))
	if got := reasonOnly.lastPayload(t)["body"]; got != "需要你回應：等待權限確認：Bash" {
		t.Fatalf("body=%v, want the run's reason", got)
	}
}

func TestATranslationThatTimesOutPushesTheOriginalLine(t *testing.T) {
	ctx := context.Background()
	lineWait := 50 * time.Millisecond
	const original = "Deployed, all tests pass fine"
	tr := &fakeTranslator{enabled: true, text: "不會用到的譯文", delay: time.Minute}
	h := newDBHarness(t, func(d *Deps) {
		tr.clock = d.Clock
		d.Translator = tr
		d.LineWait = &lineWait
	})
	h.addTurn(t, "b-primary", "conv-primary", "run-primary", "t1", original, "user", nil)
	h.s.HandleEvent(ctx, NewMainNotifier(h.clock), turnEv("b-primary", "t1", "completed"))
	if got := h.lastPayload(t)["body"]; got != original {
		t.Fatalf("body=%v, want the original line after the translation timed out", got)
	}
	if tr.calls.Load() != 1 {
		t.Fatalf("translate calls=%d, want 1", tr.calls.Load())
	}
}

func TestTheSameTurnEventPushesOnlyOnceEvenAfterTheThrottleWindow(t *testing.T) {
	ctx := context.Background()
	h := newDBHarness(t)
	h.addTurn(t, "b-primary", "conv-primary", "run-primary", "t1", "已修好並推上 main", "user", nil)
	n := NewMainNotifier(h.clock)
	h.s.HandleEvent(ctx, n, turnEv("b-primary", "t1", "completed"))
	h.clock.Advance(MainThrottle + time.Second)
	h.s.HandleEvent(ctx, n, turnEv("b-primary", "t1", "completed"))
	if got := len(h.http.Requests()); got != 1 {
		t.Fatalf("requests=%d, want 1: the same turn must not be pushed twice", got)
	}
}

func TestALowValueReplyIsJudgedAndSuppressedOnlyOnceForTheSameTurn(t *testing.T) {
	ctx := context.Background()
	low := 0.08
	pw := &fakePushWorth{scores: []*float64{&low}}
	h := newDBHarness(t, func(d *Deps) { d.PushWorth = pw })
	h.addTurn(t, "b-primary", "conv-primary", "run-primary", "j-ack", "已分配任務", "user", nil)
	n := NewMainNotifier(h.clock)
	h.s.HandleEvent(ctx, n, turnEv("b-primary", "j-ack", "completed"))
	h.s.HandleEvent(ctx, n, turnEv("b-primary", "j-ack", "completed"))
	if got := len(h.http.Requests()); got != 0 {
		t.Fatalf("requests=%d, want 0: a low-value reply must stay suppressed", got)
	}
	if pw.idx != 1 {
		t.Fatalf("judge calls=%d, want 1: the replayed event must not re-judge the same turn", pw.idx)
	}
}
