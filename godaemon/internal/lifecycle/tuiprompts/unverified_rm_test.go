package tuiprompts

import (
	"strings"
	"testing"
)

func TestTheUnverifiedRemovalPromptOf2358IsADangerousRmDialog(t *testing.T) {
	for _, name := range []string{"testdata/claude-2.1.358-unverified-rm.txt", "testdata/claude-2.1.358-unverified-rm-50cols.txt"} {
		screen := mustFixture(name)
		rm, ok := DangerousRmPrompt(screen)
		if !ok || !rm.Unverified || rm.Target != "" {
			t.Fatalf("%s: %+v ok=%v", name, rm, ok)
		}
		if rm.Warning != "Claude Code can't be sure it read this command the way the shell will, so it can't rule out a dangerous removal. Read the command, and don't go ahead if you can't tell what it does." {
			t.Errorf("%s: warning = %q", name, rm.Warning)
		}
		if !strings.HasPrefix(rm.Command, "for i in A B; do echo") || !strings.HasSuffix(rm.Command, "grep -i F028") {
			t.Errorf("%s: command = %q", name, rm.Command)
		}
		if tool, permission := PermissionPrompt(screen); permission {
			t.Errorf("%s: still taken for an ordinary %q permission prompt", name, tool)
		}
		if _, refusal := ParseAnswerableMenu(screen, "claude"); refusal == nil || refusal.Reason != "dangerous" {
			t.Errorf("%s: a bot must not answer it: %+v", name, refusal)
		}
	}
	quoted := "⏺ The screen said:\n  Claude Code can't be sure it read this command\n  Do you want to proceed?\n  1. Yes\n  2. No\n\n────────────\n❯ \n────────────\n"
	if _, ok := DangerousRmPrompt(quoted); ok {
		t.Error("a quote above an idle composer is not the dialog")
	}
}
