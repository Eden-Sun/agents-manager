package claude

import (
	"os"
	"testing"
)

func readClaudeFixture(t *testing.T, name string) string {
	t.Helper()
	b, err := os.ReadFile("testdata/" + name)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestClaudeParserBusyOnlyWhileTheSpinnerRowIsUp(t *testing.T) {
	p := NewParser()
	working := readClaudeFixture(t, "claude-2.1.287-linux-working.txt")
	finished := readClaudeFixture(t, "claude-2.1.287-linux-finished.txt")
	idle := readClaudeFixture(t, "claude-2.1.287-linux-idle.txt")
	if !p.StillBusy(working) {
		t.Error("working screen: StillBusy = false")
	}
	if p.StillBusy(finished) {
		t.Error("finished screen: StillBusy = true")
	}
	if p.StillBusy(idle) {
		t.Error("idle screen: StillBusy = true")
	}
}

func TestClaudeParserAnEmptyComposerAwaitsInput(t *testing.T) {
	p := NewParser()
	idle := readClaudeFixture(t, "claude-2.1.287-linux-idle.txt")
	finished := readClaudeFixture(t, "claude-2.1.287-linux-finished.txt")
	if !p.AwaitsInput(idle) {
		t.Error("idle screen: AwaitsInput = false")
	}
	if !p.AwaitsInput(finished) {
		t.Error("finished screen: AwaitsInput = false")
	}
}

func TestClaudeParserTheReplyIsReadAfterADotMarker(t *testing.T) {
	finished := readClaudeFixture(t, "claude-2.1.287-linux-finished.txt")
	got, ok := NewParser().ExtractReply(finished)
	if !ok || got != "PONG" {
		t.Errorf("ExtractReply = %q, %v; want \"PONG\", true", got, ok)
	}
}

func TestClaudeParserARunningToolRowDoesNotPullInTheSpinnerOrTheComposer(t *testing.T) {
	working := readClaudeFixture(t, "claude-2.1.287-linux-working.txt")
	got, ok := NewParser().ExtractReply(working)
	want := "Sleeping for six seconds\n  ⎿  $ sleep 6"
	if !ok || got != want {
		t.Errorf("ExtractReply = %q, %v; want %q", got, ok, want)
	}
}

func TestClaudeParserActivityIsTheSpinnerRow(t *testing.T) {
	working := readClaudeFixture(t, "claude-2.1.287-linux-working.txt")
	got, ok := NewParser().Activity(working)
	want := "Frosting… (2s · ↓ 77 tokens)"
	if !ok || got != want {
		t.Errorf("Activity = %q, %v; want %q", got, ok, want)
	}
}

func TestClaudeParserActivityFirstCharIsAlphanumericAsInRust(t *testing.T) {
	got, ok := NewParser().Activity("ͅFrosting… (2s)\n")
	if want := "ͅFrosting… (2s)"; !ok || got != want {
		t.Errorf("Activity = %q, %v; want %q", got, ok, want)
	}
}
