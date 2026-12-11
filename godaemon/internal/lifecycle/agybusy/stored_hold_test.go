package agybusy

import "testing"

func (e env) storedRows() string {
	e.t.Helper()
	var out string
	if err := e.raw.QueryRow("SELECT group_concat(id||' '||status||' '||COALESCE(agy_not_idle_at,'-')||' '||COALESCE(completed_at,'-'), ';') FROM turns").Scan(&out); err != nil {
		e.t.Fatal(err)
	}
	return out
}

func TestTheStoredHoldCheckAgreesWithThePollerAndWritesNothing(t *testing.T) {
	t.Parallel()
	e := setup(t)
	if _, err := e.raw.Exec("UPDATE runs SET status_json=? WHERE id='r'", `{"agent_state":"working","task_count":0,"pending_input_count":0,"tool_confirmation_pending":false}`); err != nil {
		t.Fatal(err)
	}
	before := e.storedRows()
	held, err := e.IsHeldStored(ctx, e.run(), "a")
	if err != nil || !held {
		t.Fatalf("statusLine 還在工作，即使沒有 not_idle_at 也要算忙: %v %v", held, err)
	}
	if _, ok := e.LiveState("r"); ok {
		t.Fatal("唯讀：不接回記憶體")
	}
	if e.storedRows() != before {
		t.Fatal("唯讀：不寫任何列")
	}
	if _, err := e.raw.Exec("UPDATE runs SET status_json=? WHERE id='r'", `{"agent_state":"idle","task_count":0,"pending_input_count":0,"tool_confirmation_pending":false,"agm_state_at":"2026-12-03T10:00:00.000Z"}`); err != nil {
		t.Fatal(err)
	}
	if held, err := e.IsHeldStored(ctx, e.run(), "a"); err != nil || held {
		t.Fatalf("沒有 not_idle_at、statusLine 是閒置：不算忙: %v %v", held, err)
	}
}
