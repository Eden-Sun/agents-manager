package tuiprompts

import (
	"os"
	"strings"
	"testing"
)

func readFixture(t *testing.T, name string) string {
	t.Helper()
	b, err := os.ReadFile("testdata/" + name)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestMuseRequestUserInputParsesWithCursorAndTextOptions(t *testing.T) {
	t.Parallel()
	menu, refusal := ParseAnswerableMenu(readFixture(t, "muse-1.4.28-request-user-input.txt"), "muse")
	if refusal != nil {
		t.Fatalf("refused: %+v", refusal)
	}
	if menu.Question != "Which color do you prefer?" {
		t.Fatalf("question = %q", menu.Question)
	}
	if len(menu.Options) != 5 || menu.Cursor != 1 || menu.Page != "1 of 2" {
		t.Fatalf("menu = %+v", menu)
	}
	if menu.Options[0].Label != "Red (Recommended) Pick red." || menu.Options[0].RequiresText {
		t.Fatalf("option 1 = %+v", menu.Options[0])
	}
	if !menu.Options[3].RequiresText || !menu.Options[4].RequiresText {
		t.Fatalf("text options must be marked: %+v", menu.Options)
	}
	if got := menu.Keys(3); len(got) != 3 || got[2] != "enter" {
		t.Fatalf("keys to option 3 = %v", got)
	}
	if menu.Fingerprint() == "" {
		t.Fatal("empty fingerprint")
	}
}

func TestClaudeAskUserQuestionParsesAndMarksTextOptions(t *testing.T) {
	t.Parallel()
	menu, refusal := ParseAnswerableMenu(readFixture(t, "claude-2.1.337-ask-user-question.txt"), "claude")
	if refusal != nil {
		t.Fatalf("refused: %+v", refusal)
	}
	if menu.Question != "Which color?" || len(menu.Options) != 5 || menu.Cursor != 1 {
		t.Fatalf("menu = %+v", menu)
	}
	if !menu.Options[3].RequiresText || !menu.Options[4].RequiresText {
		t.Fatalf("type/chat options must be marked: %+v", menu.Options)
	}
	radio, refusal := ParseAnswerableMenu(readFixture(t, "claude-2.1.290-askuserquestion-radio.txt"), "claude")
	if refusal != nil {
		t.Fatalf("radio refused: %+v", refusal)
	}
	if !strings.Contains(radio.Question, "cc2") || len(radio.Options) < 4 {
		t.Fatalf("radio menu = %+v", radio)
	}
}

func TestClaude339AskUserQuestionWithoutChatRowParses(t *testing.T) {
	t.Parallel()
	screen := readFixture(t, "claude-2.1.339-ask-user-question.txt")
	menu, refusal := ParseAnswerableMenu(screen, "claude")
	if refusal != nil {
		t.Fatalf("refused: %+v", refusal)
	}
	if menu.Question != "Which color?" || len(menu.Options) != 4 || menu.Cursor != 1 {
		t.Fatalf("menu = %+v", menu)
	}
	if menu.Options[0].RequiresText || !menu.Options[3].RequiresText {
		t.Fatalf("type-something-else must be the only text option: %+v", menu.Options)
	}
	if !AwaitsMenuChoice(screen) || !ScreenHasAnswerablePrompt(screen) {
		t.Fatal("2.1.339 question must read as awaiting a choice")
	}
	draft := readFixture(t, "claude-2.1.339-ask-user-question-unsent-draft.txt")
	if _, refusal := ParseAnswerableMenu(draft, "claude"); refusal == nil || refusal.Reason != "unsent_draft" {
		t.Fatalf("question over an unsent draft: got %+v, want unsent_draft refusal", refusal)
	}
	if !AwaitsMenuChoice(draft) {
		t.Fatal("question over an unsent draft still awaits a choice")
	}
}

func TestUnknownNumberedMenuWithSameFooterIsRefused(t *testing.T) {
	t.Parallel()
	screen := "執行前確認\n\n要繼續執行嗎？\n\n❯ 1. 繼續\n  2. 取消\nEnter to select · ↑/↓ to navigate · Esc to cancel\n"
	if _, refusal := ParseAnswerableMenu(screen, "claude"); refusal == nil || refusal.Reason != "not_a_question" {
		t.Fatalf("invented menu: got %+v", refusal)
	}
	if _, refusal := ParseAnswerableMenu(screen, "codex"); refusal == nil || refusal.Reason != "unsupported_kind" {
		t.Fatalf("codex without a real fixture must be refused: got %+v", refusal)
	}
	review, err := os.ReadFile("../../composer/testdata/muse-1.4.28-question-review.txt")
	if err != nil {
		t.Fatal(err)
	}
	if _, refusal := ParseAnswerableMenu(string(review), "muse"); refusal == nil || refusal.Reason != "review" {
		t.Fatalf("muse review page: got %+v", refusal)
	}
	stale := "◇ Request user input Color — running (3s)\n\nWhich color do you prefer?\n\n⟩ 1. Red\n  2. Green\n\n  Enter to select · ↑/↓ to move\n\nYou selected Green.\n❯ Type here\n"
	if _, refusal := ParseAnswerableMenu(stale, "muse"); refusal == nil || refusal.Reason != "not_a_question" {
		t.Fatalf("answered muse question still visible: got %+v", refusal)
	}
	staleOutput := "◇ Request user input Color — running (3s)\n\nWhich color do you prefer?\n\n⟩ 1. Red\n  2. Green\n\n  Enter to select · ↑/↓ to move\n\n◆ Done.\n\n❯\n"
	if _, refusal := ParseAnswerableMenu(staleOutput, "muse"); refusal == nil || refusal.Reason != "not_a_question" {
		t.Fatalf("muse question followed by agent output: got %+v", refusal)
	}
	noFooter := "◇ Request user input Color — running (3s)\n\nWhich color do you prefer?\n\n⟩ 1. Red\n  2. Green\n"
	if _, refusal := ParseAnswerableMenu(noFooter, "muse"); refusal == nil || refusal.Reason != "not_a_question" {
		t.Fatalf("muse without footer: got %+v", refusal)
	}
}

func TestMultiSelectAndRefusedScreensNeverParse(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name, file, kind, reason string
	}{
		{"multi", "claude-2.1.281-askuserquestion-multiselect.txt", "claude", "multi_select"},
		{"permission", "claude-2.1.286-bash-permission.txt", "claude", "permission"},
		{"dangerous", "claude-2.1.281-dangerous-rm.txt", "claude", "dangerous"},
		{"trust", "claude-2.1.331-trust-24rows.txt", "claude", "trust"},
		{"trust 2.1.353", "claude-2.1.353-trust.txt", "claude", "trust"},
		{"grok trust", "grok-1.0.46-trust-dialog.txt", "grok", "trust"},
		{"onboarding", "claude-2.1.278-onboarding-theme.txt", "claude", "login"},
	}
	for _, tc := range cases {
		_, refusal := ParseAnswerableMenu(readFixture(t, tc.file), tc.kind)
		if refusal == nil || refusal.Reason != tc.reason {
			t.Fatalf("%s: got %+v, want reason %s", tc.name, refusal, tc.reason)
		}
	}
	payment := "Choose a plan\n❯ 1. Pro\n  2. Team\nPlease add a payment method to continue.\nEnter to select"
	if _, refusal := ParseAnswerableMenu(payment, "claude"); refusal == nil || refusal.Reason != "payment" {
		t.Fatalf("payment: got %+v", refusal)
	}
	if _, refusal := ParseAnswerableMenu(readFixture(t, "claude-2.1.287-linux-idle.txt"), "claude"); refusal == nil || refusal.Reason != "not_a_question" {
		t.Fatalf("idle: got %+v", refusal)
	}
	if _, refusal := ParseAnswerableMenu(readFixture(t, "muse-1.4.28-request-user-input.txt"), "grok"); refusal == nil || refusal.Reason != "unsupported_kind" {
		t.Fatalf("grok unsupported: got %+v", refusal)
	}
	if _, refusal := ParseAnswerableMenu(readFixture(t, "muse-1.4.28-request-user-input.txt"), "agy"); refusal == nil || refusal.Reason != "unsupported_kind" {
		t.Fatalf("agy unsupported: got %+v", refusal)
	}
}
