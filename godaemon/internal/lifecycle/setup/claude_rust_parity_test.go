package setup

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestLocalClaudeSettingsMatchTheRustRenderingByteForByte(t *testing.T) {
	h := newHarness(t, "")
	inject(t, h, "claude", false, nil)
	data := h.Meta.DataDir()
	path := filepath.Join(data, "bots", "b", "claude-settings.json")
	want, err := os.ReadFile("testdata/rust/claude_local_settings.json")
	if err != nil {
		t.Fatal(err)
	}
	if got := read(t, path); got != strings.ReplaceAll(string(want), "{DATA}", data) {
		t.Fatalf("claude-settings.json differs from the Rust rendering:\n%s", got)
	}
}

func TestRemoteClaudeSettingsMatchTheRustRenderingByteForByte(t *testing.T) {
	p := remotePaths("/h/.config/agents-manager/kill-guard.sh")
	got, err := prettyJSON(remoteClaudeSettings(p, testBot("claude"), "Asia/Taipei", false))
	if err != nil {
		t.Fatal(err)
	}
	want, err := os.ReadFile("testdata/rust/claude_remote_settings.json")
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != string(want) {
		t.Fatalf("remote claude-settings.json differs from the Rust rendering:\n%s", got)
	}
}
