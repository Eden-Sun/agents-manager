package composer

import "testing"

func TestSameFrameIgnoresOutsideRowsAndRejectsAMovedOrEditedBox(t *testing.T) {
	rule := "────────────"
	box := "history\n" + rule + "\n❯ prompt\n" + rule + "\n"
	if !SameFrame("claude", box+"timer 1s", box+"timer 2s") {
		t.Fatal("rows outside the box are irrelevant")
	}
	if SameFrame("claude", box, "more\n"+box) {
		t.Fatal("a moved box is a different snapshot")
	}
	if SameFrame("claude", box, "history\n"+rule+"\n❯ other\n"+rule+"\n") {
		t.Fatal("an edited box is a different snapshot")
	}
	if SameFrame("claude", "❯ prompt", "❯ prompt") {
		t.Fatal("an incomplete frame is not evidence")
	}
}
