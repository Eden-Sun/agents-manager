package tuiprompts

import (
	"strings"
	"testing"
)

const autoModeBlockedFixture = "testdata/claude-2.1.347-auto-mode-blocked.txt"

func TestClaude347AutoModeBlockedPromptIsAwaitingInput(t *testing.T) {
	screen := mustFixture(autoModeBlockedFixture)
	if !IsAutoModeBlockedPrompt(screen) {
		t.Error("2.1.347 blocked prompt should be recognised")
	}
	if !AwaitsMenuChoice(screen) {
		t.Error("blocked prompt should await a choice")
	}
	if !ScreenHasAnswerablePrompt(screen) {
		t.Error("blocked prompt should have something to answer")
	}
	if _, ok := PermissionPrompt(screen); ok {
		t.Error("blocked prompt is not a numbered permission menu")
	}
	prompt, ok := ParseAutoModeBlockedPrompt(screen)
	if !ok || !prompt.Once || !prompt.Always {
		t.Fatalf("parsed = %+v, %v", prompt, ok)
	}
	if !strings.Contains(prompt.Question, "did not run") {
		t.Errorf("question = %q", prompt.Question)
	}
}

func TestClaude347AutoModeBlockedParsesChordChoices(t *testing.T) {
	menu, refusal := ParseAnswerableMenu(mustFixture(autoModeBlockedFixture), "claude")
	if refusal != nil {
		t.Fatalf("refused: %+v", refusal)
	}
	if len(menu.Options) != 2 {
		t.Fatalf("options = %+v", menu.Options)
	}
	if menu.Options[0].Label != "Allow once (ctrl+x o)" || menu.Options[1].Label != "Always allow (ctrl+x y)" {
		t.Fatalf("labels = %+v", menu.Options)
	}
	if got := menu.Keys(1); len(got) != 2 || got[0] != "ctrl+x" || got[1] != "o" {
		t.Fatalf("keys(1) = %v", got)
	}
	if got := menu.Keys(2); len(got) != 2 || got[0] != "ctrl+x" || got[1] != "y" {
		t.Fatalf("keys(2) = %v", got)
	}
	if menu.Fingerprint() == "" {
		t.Fatal("empty fingerprint")
	}
	if _, refusal := ParseAnswerableMenu(mustFixture(autoModeBlockedFixture), "codex"); refusal == nil || refusal.Reason != "unsupported_kind" {
		t.Fatalf("codex blocked = %+v", refusal)
	}
}

func TestClaude347AutoModeBlockedHintForms(t *testing.T) {
	screen := mustFixture(autoModeBlockedFixture)
	upper := strings.Replace(screen, "ctrl+x o to allow once · ctrl+x y to always allow", "CTRL+X O TO ALLOW ONCE · CTRL+X Y TO ALWAYS ALLOW", 1)
	if !IsAutoModeBlockedPrompt(upper) {
		t.Error("uppercase hints should be recognised")
	}
	if _, ok := ParseAutoModeBlockedPrompt(upper); !ok {
		t.Error("uppercase hints should parse")
	}
	separate := strings.Replace(screen, "  ctrl+x o to allow once · ctrl+x y to always allow\n", "  ctrl+x o to allow once\n  ctrl+x y to always allow\n", 1)
	if !IsAutoModeBlockedPrompt(separate) {
		t.Error("separate hint lines should be recognised")
	}
	if _, ok := ParseAutoModeBlockedPrompt(separate); !ok {
		t.Error("separate hint lines should parse")
	}
	aboveComposer := screen + "────────────────────────────────\n❯\n────────────────────────────────\n  ⏵⏵ auto mode on (shift+tab to cycle)\n"
	if !IsAutoModeBlockedPrompt(aboveComposer) {
		t.Error("hints above an empty composer should be recognised")
	}
	oneHint := strings.Replace(screen, " · ctrl+x y to always allow", "", 1)
	if !IsAutoModeBlockedPrompt(oneHint) {
		t.Error("one hint alone is still awaiting input")
	}
	if _, ok := ParseAutoModeBlockedPrompt(oneHint); ok {
		t.Error("one hint alone must not parse for delegated answering")
	}
	if _, refusal := ParseAnswerableMenu(oneHint, "claude"); refusal == nil || refusal.Reason != "not_a_question" {
		t.Errorf("one hint delegated = %+v", refusal)
	}
	noAllow := strings.Replace(screen, "ctrl+x o to allow once · ctrl+x y to always allow", "ctrl+x o · ctrl+x y", 1)
	if !IsAutoModeBlockedPrompt(noAllow) {
		t.Error("bare key hints are still awaiting input")
	}
	if _, ok := ParseAutoModeBlockedPrompt(noAllow); ok {
		t.Error("bare key hints without allow wording must not parse for delegated answering")
	}
}

func TestClaude347AutoModeBlockedStrictRefusals(t *testing.T) {
	screen := mustFixture(autoModeBlockedFixture)
	filled := screen + "────────────────────────────────\n❯ draft text\n────────────────────────────────\n"
	if _, ok := ParseAutoModeBlockedPrompt(filled); ok {
		t.Error("filled composer below must refuse delegated answering")
	}
	quoted := screen + "✻ Cooked for 3s · done 8:19 AM\n" + idleClaude
	if IsAutoModeBlockedPrompt(quoted) {
		t.Error("quoted blocked prompt over an idle composer is not open")
	}
	unchecked := mustFixture("testdata/claude-2.1.346-auto-mode-unchecked-denied.txt")
	if IsAutoModeBlockedPrompt(unchecked) {
		t.Error("2.1.346 unchecked denial without hints is not a blocked prompt")
	}
	noContext := "⏺ Something stopped.\n  ctrl+x o to allow once · ctrl+x y to always allow\n"
	if IsAutoModeBlockedPrompt(noContext) {
		t.Error("hints without auto-mode blocked context are not an auto-mode prompt")
	}
}
