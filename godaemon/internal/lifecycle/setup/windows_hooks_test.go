package setup

import (
	"context"
	"encoding/json"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

type exeOverrideMeta struct {
	ports.RuntimeMeta
	exe string
}

func (m exeOverrideMeta) ExePath() string { return m.exe }

func TestLocalClaudeSettingsUseExecFormAndPowerShellGuardOnWindows(t *testing.T) {
	old := isWindows
	isWindows = true
	defer func() { isWindows = old }()

	h := newHarness(t, "")
	exeWithSpace := `C:\Users\John Smith\agents-managerd.exe`
	h.InterruptHook = func(context.Context, string) bool { return true }
	h.Meta = exeOverrideMeta{RuntimeMeta: h.Meta, exe: exeWithSpace}
	inject(t, h, "claude", false, nil)
	path := filepath.Join(h.Meta.DataDir(), "bots", "b", "claude-settings.json")
	var v map[string]any
	if err := json.Unmarshal([]byte(read(t, path)), &v); err != nil {
		t.Fatal(err)
	}
	if _, ok := v["statusLine"]; ok {
		t.Fatalf("statusLine present on Windows: %v", v["statusLine"])
	}
	wantArgs := []any{"hook", "claude", "--bot", "b", "--port", "7791", "--data-dir", h.Meta.DataDir()}
	hooks := v["hooks"].(map[string]any)

	pre := hooks["PreToolUse"].([]any)
	if len(pre) != 1 {
		t.Fatalf("PreToolUse len = %d", len(pre))
	}
	preEntry := pre[0].(map[string]any)
	if preEntry["matcher"] != "Bash|PowerShell" {
		t.Errorf("PreToolUse matcher = %v", preEntry["matcher"])
	}
	preHook := preEntry["hooks"].([]any)[0].(map[string]any)
	if preHook["command"] != exeWithSpace {
		t.Errorf("PreToolUse command = %v, want %s", preHook["command"], exeWithSpace)
	}
	if !reflect.DeepEqual(preHook["args"], wantArgs) {
		t.Errorf("PreToolUse args = %#v, want %#v", preHook["args"], wantArgs)
	}
	if preHook["onFailure"] != "block" {
		t.Errorf("PreToolUse onFailure = %v", preHook["onFailure"])
	}

	for _, ev := range []string{"SessionStart", "Stop", "UserPromptSubmit", "Notification", "Interrupt", "PreCompact", "PostCompact", "StopFailure", "SubagentStart", "SubagentStop"} {
		entry := hooks[ev].([]any)[0].(map[string]any)
		hk := entry["hooks"].([]any)[0].(map[string]any)
		if hk["command"] != exeWithSpace {
			t.Errorf("%s command = %v", ev, hk["command"])
		}
		if !reflect.DeepEqual(hk["args"], wantArgs) {
			t.Errorf("%s args = %#v", ev, hk["args"])
		}
		if _, has := hk["onFailure"]; has {
			t.Errorf("%s must not set onFailure: %v", ev, hk["onFailure"])
		}
	}

	post := hooks["PostToolUse"].([]any)
	var matchers []string
	for _, raw := range post {
		m := raw.(map[string]any)
		matchers = append(matchers, m["matcher"].(string))
		hk := m["hooks"].([]any)[0].(map[string]any)
		if hk["command"] != exeWithSpace || !reflect.DeepEqual(hk["args"], wantArgs) {
			t.Errorf("PostToolUse %s hook = %#v", m["matcher"], hk)
		}
	}
	if !reflect.DeepEqual(matchers, []string{"Bash", "PowerShell", "AskUserQuestion"}) {
		t.Errorf("PostToolUse matchers = %v", matchers)
	}
}

func TestWindowsRefusesClaudeTooOldForExecHooks(t *testing.T) {
	old, oldVersion := isWindows, windowsClaudeVersion
	isWindows = true
	defer func() { isWindows, windowsClaudeVersion = old, oldVersion }()
	for version, refused := range map[string]bool{"2.1.138 (Claude Code)": true, "2.1.139 (Claude Code)": false, "2.1.294 (Claude Code)": false, "": false} {
		windowsClaudeVersion = func(context.Context) string { return version }
		h := newHarness(t, "")
		_, err := h.InjectedArgs(t.Context(), testBot("claude"), localProject(), map[string]string{})
		if (err != nil) != refused || refused && !strings.Contains(err.Error(), "update Claude Code") {
			t.Errorf("%q: %v", version, err)
		}
	}
}
