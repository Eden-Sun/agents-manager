package capture

import "testing"

func TestActivityShapeReadsSpinnerRowsOnly(t *testing.T) {
	for _, s := range []string{
		"Cooking… (3s · ↓ 1.0k tokens)",
		"· Philosophising… (33m 33s · ↓ 94.9k tokens)",
		"✢ Baking… (45s)",
	} {
		if !IsActivityShape(s) {
			t.Errorf("IsActivityShape(%q) = false", s)
		}
	}
	for _, s := range []string{
		"還剩 · 3 tasks left",
		"· Run in another terminal: security unlock-keychain",
		"Time left · about 5 minutes",
	} {
		if IsActivityShape(s) {
			t.Errorf("IsActivityShape(%q) = true", s)
		}
	}
}
