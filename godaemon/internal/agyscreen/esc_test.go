package agyscreen

import (
	"os"
	"path/filepath"
	"testing"
)

func TestAfterEscReadsTheRecordedAgyScreens(t *testing.T) {
	for name, want := range map[string]EscResult{
		"plain_running":                EscStillRunning,
		"plain_interrupted":            EscInterrupted,
		"item_focused_running":         EscStillRunning,
		"item_unfocused_still_running": EscStillRunning,
		"item_interrupted":             EscInterrupted,
		"shell_running":                EscStillRunning,
		"shell_interrupted":            EscInterrupted,
		"idle_with_task":               EscIdle,
	} {
		raw, err := os.ReadFile(filepath.Join("testdata", "esc_1_6_4", name+".txt"))
		if err != nil {
			t.Fatal(err)
		}
		if got := AfterEsc(string(raw)); got != want {
			t.Errorf("%s: got %d, want %d", name, got, want)
		}
	}
	if got := AfterEsc("no composer here\n"); got != EscUnreadable {
		t.Errorf("a screen without the composer rules: got %d", got)
	}
}
