package quota

import "testing"

func TestLowThresholdScalesByPlan(t *testing.T) {
	pro := "Pro"
	max := "Max"
	ultra := "Ultra"

	w20 := &Window{UsedPct: 80}
	if !w20.LowForPlan(&pro) {
		t.Fatal("20% remaining should be low for Pro")
	}
	if w20.LowForPlan(&max) {
		t.Fatal("20% remaining should not be low for Max (threshold 6%)")
	}
	if w20.LowForPlan(&ultra) {
		t.Fatal("20% remaining should not be low for Ultra (threshold 3%)")
	}

	w5 := &Window{UsedPct: 95}
	if !w5.LowForPlan(&max) {
		t.Fatal("5% remaining should be low for Max")
	}
	if w5.LowForPlan(&ultra) {
		t.Fatal("5% remaining should not be low for Ultra (threshold 3%)")
	}

	w2 := &Window{UsedPct: 98}
	if !w2.LowForPlan(&ultra) {
		t.Fatal("2% remaining should be low for Ultra")
	}
}
