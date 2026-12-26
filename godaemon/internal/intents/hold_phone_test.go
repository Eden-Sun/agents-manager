package intents

import "testing"

func TestPhoneModeHoldsTheQueueWithoutPretendingToRestart(t *testing.T) {
	h := NewHolds()
	h.SetPhone("b", true, false, "plan")
	if !h.OnPhone("b") || !h.PhoneBlocksStart("b") || h.InProgress("b") || h.OnPhone("c") {
		t.Fatal("phone mode")
	}
	h.SetPhone("b", true, true, "plan")
	if !h.OnPhone("b") || h.PhoneBlocksStart("b") {
		t.Fatal("a stuck bot must be startable by hand")
	}
	h.SetPhone("b", false, false, "")
	if h.OnPhone("b") || h.PhoneBlocksStart("b") {
		t.Fatal("still held")
	}
}
