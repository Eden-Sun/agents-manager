package setup

import (
	"strings"
	"testing"
)

func TestClaudeInChromeAddsOneLineToThePerBotPartOnly(t *testing.T) {
	b := testBot("claude")
	off := PersonaText(b, "proj-abc123", nil)
	if strings.Contains(off, "Claude in Chrome") {
		t.Fatal("default is off")
	}
	b.ArgsJSON = `["--chrome"]`
	if on := PersonaText(b, "proj-abc123", nil); on != off+"\n"+claudeChromeNote || strings.Contains(claudeChromeNote, "\n") {
		t.Fatalf("want exactly one extra last line, got %q", strings.TrimPrefix(on, off))
	}
	b.ArgsJSON = `["--chrome","--no-chrome"]`
	if PersonaText(b, "proj-abc123", nil) != off {
		t.Fatal("--no-chrome wins when it is last")
	}
	b.Kind, b.ArgsJSON = "muse-claude", `["--chrome"]`
	if strings.Contains(PersonaText(b, "proj-abc123", nil), claudeChromeNote) {
		t.Fatal("muse-claude is excluded")
	}
}
