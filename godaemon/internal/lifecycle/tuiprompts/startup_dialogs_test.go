package tuiprompts

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestClaude2339StartupQuestionsAreRecognisedAndNeverAnswered(t *testing.T) {
	t.Parallel()
	for name, want := range map[string]StartupDialog{
		"claude-2.1.339-synth-remote-control-question.txt":   RemoteControlQuestion,
		"claude-2.1.339-synth-managed-settings-question.txt": ManagedSettingsQuestion,
		"claude-2.1.339-synth-account-switch-question.txt":   AccountSwitchQuestion,
	} {
		screen := readFixture(t, name)
		got, ok := ClaudeStartupDialog(screen)
		if !ok || got != want || got.Label() == "" {
			t.Errorf("%s: got %v ok=%v, want %v", name, got, ok, want)
		}
		if !ScreenHasAnswerablePrompt(screen) {
			t.Errorf("%s: must read as waiting on the user", name)
		}
		if _, refusal := ParseAnswerableMenu(screen, "claude"); refusal == nil {
			t.Errorf("%s: a delegated answer must be refused, got %+v", name, refusal)
		}
	}
}

func TestTheUnnumberedAccountQuestionIsNotLeftToTheNumberedMenuCheck(t *testing.T) {
	t.Parallel()
	screen := readFixture(t, "claude-2.1.339-synth-account-switch-question.txt")
	if AwaitsMenuChoice(screen) {
		t.Fatal("fixture no longer exercises the un-numbered case")
	}
	if !IsClaudeStartupDialog(screen) {
		t.Fatal("un-numbered account question not recognised")
	}
}

func TestStartupQuestionCuesInRepliesOrPermissionPromptsAreNotStartupQuestions(t *testing.T) {
	t.Parallel()
	rule := strings.Repeat("─", 60)
	for name, screen := range map[string]string{
		"reply above idle composer": "⏺ I turned on Remote Control; managed settings say exit Claude Code.\n" + rule + "\n❯ \n" + rule + "\n",
		"reply with no cursor":      "⏺ This session belongs to another account, so I continued in a copy.\n",
		"bash permission":           rule + "\n Bash command\n\n   claude --remote-control  # remote control on\n   Turn on remote control\n\n Do you want to proceed?\n ❯ 1. Yes\n   2. No\n\n esc to cancel · tab to amend\n",
	} {
		if d, ok := ClaudeStartupDialog(screen); ok {
			t.Errorf("%s: misread as %v", name, d)
		}
	}
}

func TestNoExistingClaudeCaptureReadsAsAStartupQuestion(t *testing.T) {
	t.Parallel()
	paths, err := filepath.Glob("testdata/claude-*")
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range paths {
		if strings.Contains(p, "-synth-") {
			continue
		}
		b, err := os.ReadFile(p)
		if err != nil {
			t.Fatal(err)
		}
		if d, ok := ClaudeStartupDialog(string(b)); ok {
			t.Errorf("%s misread as %v", p, d)
		}
	}
}
