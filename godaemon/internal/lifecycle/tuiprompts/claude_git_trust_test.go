package tuiprompts

import "testing"

func TestClaude2352GitApprovalWithUntrustedRepoNoteIsABashPrompt(t *testing.T) {
	for _, file := range []string{
		"testdata/claude-2.1.352-bash-git-untrusted-repo.txt",
		"testdata/claude-2.1.352-bash-git-add.txt",
	} {
		screen := mustFixture(file)
		if tool, ok := PermissionPrompt(screen); !ok || tool != "Bash" {
			t.Errorf("%s: PermissionPrompt = %q, %v; want Bash, true", file, tool, ok)
		}
		if !ScreenHasAnswerablePrompt(screen) {
			t.Errorf("%s: should have something to answer", file)
		}
	}
}
