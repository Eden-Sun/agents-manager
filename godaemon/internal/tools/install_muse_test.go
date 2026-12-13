package tools

import (
	"strings"
	"testing"
)

func TestMuseInstallCommandAndPromptMatchRust(t *testing.T) {
	command, ok := InstallShellCommand("muse")
	if !ok || command != "curl -fsSL https://dev.meta.ai/install.sh | bash" {
		t.Fatalf("muse install command = %q, %v", command, ok)
	}
	prompt, ok := InstallPrompt("muse")
	if !ok {
		t.Fatal("muse has no install prompt")
	}
	for _, want := range []string{"Meta Muse Code", "`" + command + "`（官方安裝腳本）", "執行 `muse login`", "`muse --version`", "~/.muse/bin"} {
		if !strings.Contains(prompt, want) {
			t.Fatalf("muse install prompt lacks %q:\n%s", want, prompt)
		}
	}
	if _, ok := InstallShellCommand("muse-claude"); ok {
		t.Fatal("muse-claude installs the claude CLI and has no install command of its own")
	}
}
