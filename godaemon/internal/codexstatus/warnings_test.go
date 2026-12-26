package codexstatus

import "testing"

func TestTheWarningCountIsReadFromBothBottomRowLayouts(t *testing.T) {
	const model = "  gpt-6 high · ~/p · Context 3% used"
	for name, c := range map[string]struct {
		screen string
		n      int
		seen   bool
	}{
		"same row":    {"› \n\n  ← for agents · ? for shortcuts        ⚠ 7 warnings · f2 to view\n", 7, true},
		"own row":     {"› \n\n" + model + "\n                  ⚠ 2 warnings · f2 to view\n", 2, true},
		"model row":   {"› \n\n" + model + "        ⚠ 1 warning · f2 to view\n", 1, true},
		"short":       {"› \n\n  ← for agents   ⚠ 2 · f2\n", 2, true},
		"shortest":    {"› \n\n           ⚠ 3\n", 3, true},
		"gone":        {"› \n\n" + model + "\n", 0, true},
		"esc hint":    {"› \n\n" + model + "\n  esc again to edit previous message\n", 0, false},
		"slash menu":  {"› /\n\n  /model     choose a model\n  /review    review changes\n", 0, false},
		"quoted":      {"• ⚠ 7 warnings · f2 to view\n\n› \n\n" + model + "\n", 0, true},
		"no composer": {"  Warnings · 1 of 2 · Startup\n  ⚠ 7 warnings · f2 to view\n", 0, false},
	} {
		if n, seen := WarningCount(c.screen); n != c.n || seen != c.seen {
			t.Fatal(name, n, seen)
		}
	}
}
