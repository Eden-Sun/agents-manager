package composer

import (
	"os"
	"strings"
	"testing"
)

func TestMuseComposerTextIsNoneWhenTheFirstRowIsOffScreen(t *testing.T) {
	fixture, err := os.ReadFile("testdata/muse-1.4.28-draft-tall-wrap.txt")
	if err != nil {
		t.Fatal(err)
	}
	got, ok := ComposerText("muse", string(fixture))
	if ok || got != "" {
		t.Fatalf("first row off screen must return no text, never a half draft: ok=%v got=%q", ok, got)
	}
	rule := strings.Repeat("─", 80)
	synthetic := "❯ earlier prompt echo\n\n" + rule + "\n  indented draft row\n  more draft rows\n" + rule + "\n  muse-ember-1.1 · low\n"
	got, ok = ComposerText("muse", synthetic)
	if ok || got != "" {
		t.Fatalf("indented continuation rows alone must not be returned as the draft: ok=%v got=%q", ok, got)
	}
}

func TestMuseDraftInteriorRulesAndChoicesAreNotAPermissionPrompt(t *testing.T) {
	rule := strings.Repeat("─", 80)
	interior := "◆ Reply.\n\n" + rule + "\n❯ first line\n  " + rule + "\n  ⟩ quoted approval choice\n  more draft\n" + rule + "\n  muse-ember-1.1 · low\n"
	if got := MuseBlocked(interior); got != MuseNotBlocked {
		t.Fatalf("a choice line inside the draft is not a permission prompt: %v", got)
	}
	if got := MuseBoxState(interior); got != BoxNonEmpty {
		t.Fatalf("draft with interior rules is a non-empty box: %v", got)
	}
	approval := "◆ Reply.\n\n" + rule + "\nWould you like to run the following command?\n\n⟩ 1. Allow this stage once (y)\n" + rule + "\n  muse-ember-1.1 · low\n"
	if got := MuseBlocked(approval); got != MuseApproval {
		t.Fatalf("a top-level choice row is an approval prompt: %v", got)
	}
	if got := MuseBoxState(approval); got != BoxUnready {
		t.Fatalf("approval prompt box is unready: %v", got)
	}
}

func TestMuseTallDraftInViewStillReadsTheWholeText(t *testing.T) {
	var b strings.Builder
	b.WriteString("◆ Reply.\n\n────────\n❯ first line\n")
	for i := range 60 {
		b.WriteString("  line " + itoa(i) + "\n")
	}
	b.WriteString("────────\n  muse-ember-1.1 · low\n")
	parts := []string{"first line"}
	for i := range 60 {
		parts = append(parts, "line "+itoa(i))
	}
	got, ok := ComposerText("muse", b.String())
	if !ok || got != strings.Join(parts, "\n") {
		t.Fatalf("a tall draft whose first row is in view reads whole: ok=%v got=%q", ok, got)
	}
}

func itoa(i int) string {
	if i == 0 {
		return "0"
	}
	var digits []byte
	for i > 0 {
		digits = append([]byte{byte('0' + i%10)}, digits...)
		i /= 10
	}
	return string(digits)
}
