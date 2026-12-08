package claudemode

import (
	"os"
	"strings"
	"testing"
)

func lastNonBlankLine(t *testing.T, path string) string {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(string(raw), "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		if strings.TrimSpace(lines[i]) != "" {
			return strings.TrimSuffix(lines[i], "\r")
		}
	}
	t.Fatal("fixture has no non-blank line")
	return ""
}

func TestTheFourPermissionModeRowsMatchAndAPausedReplyDoesNot(t *testing.T) {
	for _, row := range []string{
		"⏸ manual mode on · ← for agents",
		"⏸ manual mode on · ? for shortcuts",
		"⏸ plan mode on (shift+tab to cycle) · ← for agents",
		"⏵⏵ accept edits on (shift+tab to cycle) · ← for agents",
		"⏵⏵ bypass permissions on (shift+tab to cycle)",
		"bypass permissions on · ← for agents",
		"permissions on (shift+tab to cycle)",
		"(Shift+Tab to cycle) · ← for agents",
	} {
		if !IsModeRow(row) {
			t.Errorf("%q should be a mode row", row)
		}
	}
	for _, reply := range []string{
		"⏸ 暫停：等使用者決定 · mode on 的說明",
		"⏸ 暫停部署",
		"⏸ plan mode on the left is still default",
		"⏸ Quoted status: plan mode on",
		"⏸ The manual mode on label is confusing here.",
		"The manual mode on label is confusing here.",
		"我把 bypass permissions on 這個模式關掉了",
	} {
		if IsModeRow(reply) {
			t.Errorf("%q should not be a mode row", reply)
		}
	}
	row := lastNonBlankLine(t, "../../../crates/am-lifecycle/src/lifecycle/fixtures/claude-2.1.288-manual-mode-finished.txt")
	if !IsModeRow(row) {
		t.Errorf("fixture row %q should be a mode row", row)
	}
}

func TestOneModeRowCheckCoversAllFourModesAndNotAPausedReply(t *testing.T) {
	for _, row := range []string{
		"⏵⏵ bypass permissions on (shift+tab to cycle)",
		"⏵⏵ bypass permissions on (shift+tab to cycle) · ← for agents",
		"⏵⏵ bypass permissions on · 1 shell · ← for agents",
		"  ⏵⏵ bypass permissions on  ",
		"⏵⏵ accept edits on (shift+tab to cycle) · ← for agents",
		"⏵⏵ accept edits on · ? for shortcuts",
		"⏸ plan mode on (shift+tab to cycle) · ← for agents",
		"⏸ plan mode on · ? for shortcuts",
		"⏸ manual mode on · ← for agents",
		"⏸ manual mode on · ? for shortcuts",
		"⏸ manual mode on",
		"bypass permissions on · ← for agents",
		"permissions on (shift+tab to cycle)",
		"(Shift+Tab to cycle) · ← for agents",
	} {
		if !IsModeRow(row) {
			t.Errorf("%q should be a mode row", row)
		}
	}
	for _, reply := range []string{
		"⏸ 暫停：等使用者決定 · mode on 的說明",
		"⏸ 暫停部署",
		"⏸ Paused: waiting for the user · manual mode on is the default",
		"⏸ The manual mode on label is confusing here.",
		"我把 bypass permissions on 這個模式關掉了",
		"manual mode on 是 2.1.288 的預設",
		"",
	} {
		if IsModeRow(reply) {
			t.Errorf("%q should not be a mode row", reply)
		}
	}
	last := lastNonBlankLine(t, "../../../crates/am-lifecycle/src/lifecycle/fixtures/claude-2.1.288-manual-mode-finished.txt")
	if !IsModeRow(last) {
		t.Errorf("fixture row %q should be a mode row", last)
	}
}
