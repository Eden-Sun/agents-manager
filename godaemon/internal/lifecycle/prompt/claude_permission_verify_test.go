package prompt

import (
	"os"
	"testing"
)

func TestNoPromptIsTypedWhileAClaudePermissionPromptIsOpen(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"claude-2.1.337-bash-permission.txt", "claude-2.1.340-synth-accept-edits-mv-permission.txt"} {
		b, err := os.ReadFile("../tuiprompts/testdata/" + name)
		if err != nil {
			t.Fatal(err)
		}
		e := newGuardEnv(t, "claude", string(b))
		r, ok := e.g.AgentPromptDialogReason("claude", string(b))
		eq(t, ok && r == "dialog_open", true, name, r)
		eq(t, lcBody(t, e.ready(t))["reason"], "dialog_open", name)
		e.noInput(t)
	}
}
