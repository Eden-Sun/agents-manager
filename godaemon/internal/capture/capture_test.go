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

func TestActivityShapeIgnoresProse(t *testing.T) {
	for _, s := range []string{"等一下… (我先看看)", "好的… (see the note below)"} {
		if IsActivityShape(s) {
			t.Fatalf("prose read as activity: %q", s)
		}
	}
	for _, s := range []string{"Boogieing… (3m 18s · ↓ 11.0k tokens)", "✢ Improvising… (5s)"} {
		if !IsActivityShape(s) {
			t.Fatalf("activity not recognised: %q", s)
		}
	}
}

func TestActivityShapeLeadingMarkFollowsRustIsAlphanumeric(t *testing.T) {
	for _, s := range []string{"\u0345… (3s)", "Ⅻ… (3s)"} {
		if !IsActivityShape(s) {
			t.Fatalf("leading alphanumeric not recognised: %q", s)
		}
	}
}
