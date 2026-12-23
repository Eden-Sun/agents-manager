package schedules

import (
	"context"
	"testing"
)

type countingModel struct{ calls int }

func (m *countingModel) Classify(context.Context, string) (string, bool) {
	m.calls++
	return "success", true
}

func TestOneSettlePassAsksTheOutcomeModelOnlyWithinItsBudgetAndLeavesTheRestQueued(t *testing.T) {
	_, store, _ := newRunner(t, baseSeed)
	for _, id := range []string{"1", "2", "3"} {
		s := seedSchedule(t, store, "s"+id)
		seedOccurrence(t, store, s, "o"+id)
		insertTurn(t, store, "t"+id, "completed", "ok", nil)
		insertReply(t, store, "m"+id, "t"+id, "已完成")
		queue(t, store, "o"+id, "t"+id)
	}
	plain := seedSchedule(t, store, "s4")
	seedOccurrence(t, store, plain, "o4")
	insertTurn(t, store, "t4", "failed", "failed", nil)
	queue(t, store, "o4", "t4")

	model := &countingModel{}
	const now = "2026-12-02T09:01:00.000Z"
	settled, err := settleWithin(context.Background(), store, now, model, 0)
	if err != nil {
		t.Fatal(err)
	}
	if model.calls != 1 {
		t.Fatalf("a pass whose budget is spent asks the model once so it always makes progress, got %d calls", model.calls)
	}
	done, waiting := 0, 0
	for _, id := range []string{"o1", "o2", "o3"} {
		switch getOcc(t, store, id).Status {
		case "done":
			done++
		case "queued":
			waiting++
		}
	}
	if done != 1 || waiting != 2 {
		t.Fatalf("one occurrence settles and the others wait for the next pass: done=%d queued=%d", done, waiting)
	}
	if o := getOcc(t, store, "o4"); o.Status != "failed" {
		t.Fatalf("an occurrence that needs no model call settles in the same pass, status=%s", o.Status)
	}
	if len(settled) != 2 {
		t.Fatalf("transitions = %d, want the classified one and the plain failure", len(settled))
	}

	for range 2 {
		if _, err := settleWithin(context.Background(), store, now, model, 0); err != nil {
			t.Fatal(err)
		}
	}
	for _, id := range []string{"o1", "o2", "o3"} {
		if o := getOcc(t, store, id); o.Status != "done" {
			t.Fatalf("%s must settle on a later pass, status=%s", id, o.Status)
		}
	}
	if model.calls != 3 {
		t.Fatalf("each reply is classified exactly once, got %d calls", model.calls)
	}

	all := &countingModel{}
	_, store2, _ := newRunner(t, baseSeed)
	for _, id := range []string{"1", "2", "3"} {
		s := seedSchedule(t, store2, "s"+id)
		seedOccurrence(t, store2, s, "o"+id)
		insertTurn(t, store2, "t"+id, "completed", "ok", nil)
		insertReply(t, store2, "m"+id, "t"+id, "已完成")
		queue(t, store2, "o"+id, "t"+id)
	}
	if _, err := Settle(context.Background(), store2, now, all); err != nil || all.calls != 3 {
		t.Fatalf("within the budget every reply is classified in one pass: calls=%d err=%v", all.calls, err)
	}
}
