package maint

import (
	"encoding/json"
	"testing"
)

func TestSafetyListsAreEmptyArraysWhenThereIsNothingToReport(t *testing.T) {
	raw, err := json.Marshal(safetyOf(t, shadowStore(t, ""), nil, nil))
	if err != nil {
		t.Fatal(err)
	}
	var got map[string]json.RawMessage
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"held_leases", "delivering", "working", "in_flight", "unreadable", "blocked_waiting_for_user"} {
		if string(got[key]) != "[]" {
			t.Errorf("%s = %s, want []", key, got[key])
		}
	}
}
