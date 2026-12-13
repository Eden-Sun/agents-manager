package delivery

import (
	"os"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/tuiprompts"
)

func TestClaude2345FastModeCreditsNoticeLeavesTheComposerEmptyAndReady(t *testing.T) {
	b, err := os.ReadFile("../tuiprompts/testdata/claude-2.1.345-synth-fast-mode-credits-notice.txt")
	if err != nil {
		t.Fatal(err)
	}
	startup := string(b)
	notice := "  Fast mode is on · fast mode draws from your usage credits · /fast to turn it off\n"
	if !strings.Contains(startup, notice) {
		t.Fatal("fixture lost its notice")
	}
	rule := strings.Repeat("─", 10)
	aboveBox := strings.Replace(strings.Replace(startup, notice, "", 1), rule, strings.TrimSuffix(notice, "\n")+"\n"+rule, 1)
	for name, screen := range map[string]string{"under the banner": startup, "right above the composer": aboveBox} {
		eq(t, int(Recognizers{}.BoxState("claude", screen)), 0, name)
		eq(t, tuiprompts.ScreenHasAnswerablePrompt(screen), false, name)
	}
}

func TestAnAcceptEditsMvPermissionPromptIsNeverTypedInto(t *testing.T) {
	b, err := os.ReadFile("../tuiprompts/testdata/claude-2.1.340-synth-accept-edits-mv-permission.txt")
	if err != nil {
		t.Fatal(err)
	}
	screen := string(b)
	name, ok := tuiprompts.PermissionPrompt(screen)
	eq(t, ok && name == "Bash", true, name)
	eq(t, int(Recognizers{}.BoxState("claude", screen)), 2, "mv permission prompt")
	if _, refusal := tuiprompts.ParseAnswerableMenu(screen, "claude"); refusal == nil || refusal.Reason != "permission" {
		t.Fatalf("a delegated answer must be refused: %+v", refusal)
	}
}
