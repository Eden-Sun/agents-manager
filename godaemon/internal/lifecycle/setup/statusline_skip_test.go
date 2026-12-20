package setup

import (
	"encoding/json"
	"path/filepath"
	"testing"
)

func TestClaudeSettingsOmitsStatuslineWhenEmpty(t *testing.T) {
	if _, ok := ClaudeSettings("cmd", "", false, false, "")["statusLine"]; ok {
		t.Error("statusLine present for empty statusline")
	}
	if _, ok := ClaudeSettings("cmd", "sl", false, false, "")["statusLine"]; !ok {
		t.Error("statusLine missing for non-empty statusline")
	}
}

func TestLocalClaudeSettingsSkipStatuslineOnWindows(t *testing.T) {
	old := isWindows
	isWindows = true
	defer func() { isWindows = old }()
	h := newHarness(t, "")
	inject(t, h, "claude", false, nil)
	path := filepath.Join(h.Meta.DataDir(), "bots", "b", "claude-settings.json")
	var v map[string]any
	if err := json.Unmarshal([]byte(read(t, path)), &v); err != nil {
		t.Fatal(err)
	}
	if _, ok := v["statusLine"]; ok {
		t.Errorf("statusLine installed on Windows: %v", v["statusLine"])
	}
}
