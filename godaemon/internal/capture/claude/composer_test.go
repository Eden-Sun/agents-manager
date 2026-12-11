package claude

import (
	"strings"
	"testing"
)

const framedIdle = "⏺ done\n\n────────\n❯ \n────────\n  ⏵⏵ accept edits on (shift+tab to cycle)"

func TestComposerVisibleOnlyForTheBottomBox(t *testing.T) {
	if !ComposerVisible(framedIdle) || !ComposerVisible("hello\n❯ draft text\n  ⏵⏵ accept edits on") {
		t.Fatal("the bottom composer is not seen")
	}
	if ComposerVisible("❯ a question\n\n⏺ the answer goes on") {
		t.Fatal("an echoed prompt above a reply was taken for the composer")
	}
	if ComposerVisible("") {
		t.Fatal("an empty screen has a composer")
	}
}

func TestComposerStatusRowsSplitsTheZoneAboveAndTheFooterBelow(t *testing.T) {
	lines := strings.Split("⏺ reply\n\n✻ Thinking… (3s · esc to interrupt)\n\n────────\n❯ \n────────\n  ⏵⏵ accept edits on\n  12,345 tokens", "\n")
	status, footer, ok := ComposerStatusRows(lines)
	if !ok {
		t.Fatal("the framed composer was not recognised")
	}
	if len(status) != 2 || !ActiveStatusRow(status[0]) {
		t.Fatalf("status = %q", status)
	}
	if len(footer) != 2 || !strings.Contains(footer[0], "accept edits") {
		t.Fatalf("footer = %q", footer)
	}
}

func TestComposerStatusRowsRefusesAnUnframedOrForeignBox(t *testing.T) {
	for name, screen := range map[string]string{
		"no rule above":       "hello\n❯ \n────────\n  ⏵⏵ accept edits on",
		"no rule below":       "────────\n❯ \n  ⏵⏵ accept edits on",
		"prompt on first row": "❯ \n────────",
		"prose in the footer": "────────\n❯ \n────────\nsome reply text",
		"text under prompt":   "────────\n❯ a\nb\n────────",
	} {
		if _, _, ok := ComposerStatusRows(strings.Split(screen, "\n")); ok {
			t.Errorf("%s: accepted", name)
		}
	}
	if _, _, ok := ComposerStatusRows(strings.Split("────────\n❯ a\n  wrapped\n────────\n  esc to interrupt", "\n")); !ok {
		t.Error("an indented continuation row inside the box was refused")
	}
}

func TestActiveStatusRowNeedsALiveMarkerNearTheLeftEdge(t *testing.T) {
	for _, row := range []string{"✻ Thinking… (3s · esc to interrupt)", "  ⎿  Running… (12s)", " ⎿ Running..."} {
		if !ActiveStatusRow(row) {
			t.Errorf("%q is not active", row)
		}
	}
	for _, row := range []string{"    ✻ Thinking… (3s · esc to interrupt)", "  ⎿  Read 3 files", "⏺ plain reply", ""} {
		if ActiveStatusRow(row) {
			t.Errorf("%q is active", row)
		}
	}
}
