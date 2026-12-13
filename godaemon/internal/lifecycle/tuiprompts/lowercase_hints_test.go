package tuiprompts

import (
	"strings"
	"testing"
)

func TestClaude2341LowercaseKeyHintsStillParseAsAnAskUserQuestion(t *testing.T) {
	t.Parallel()
	screen := readFixture(t, "claude-2.1.341-ask-user-question-lowercase-hints.txt")
	menu, refusal := ParseAnswerableMenu(screen, "claude")
	if refusal != nil {
		t.Fatalf("refused: %+v", refusal)
	}
	if menu.Question != "Which color?" || len(menu.Options) != 4 || menu.Cursor != 1 {
		t.Fatalf("menu = %+v", menu)
	}
	if !menu.Options[3].RequiresText {
		t.Fatalf("Type something must stay a text option: %+v", menu.Options)
	}
	if !AwaitsMenuChoice(screen) || !ScreenHasAnswerablePrompt(screen) {
		t.Fatal("the open question must still read as a menu waiting for a choice")
	}
	upper := readFixture(t, "claude-2.1.337-ask-user-question.txt")
	if _, refusal := ParseAnswerableMenu(upper, "claude"); refusal != nil {
		t.Fatalf("the pre-2.1.341 capitalised footer must keep parsing: %+v", refusal)
	}
}

func TestClaude2341LowercaseEnterToConfirmStillOpensTheColdResumeMenu(t *testing.T) {
	t.Parallel()
	screen := func(footer string) string {
		return strings.Join([]string{
			"⏺ done",
			strings.Repeat("─", 40),
			"Resume this conversation?",
			"This conversation has been inactive for 3 hours. Resuming it will use about 12% of your 5-hour usage limit.",
			"❯ 1. Resume",
			"  2. Start a new conversation",
			footer,
		}, "\n") + "\n"
	}
	for _, footer := range []string{"Enter to confirm · Esc to cancel", "enter to confirm · esc to cancel"} {
		if choice, ok := ColdResumeChoice(screen(footer)); !ok || choice != ResumeResume {
			t.Errorf("footer %q: choice=%v ok=%v", footer, choice, ok)
		}
	}
}
