package live

import (
	"os"
	"testing"
)

const rateLimitComposer = `─ Worked for 1m 17s ────────────────────────────────────

• Model changed to gpt-6-astra high

› Ask Codex to do anything

  gpt-6-astra high · ~/project/agents-manager · Context 44% used · 5h 10% left
`

func TestAWrappedRateLimitFooterIsStillTheOpenPrompt(t *testing.T) {
	screen := `
  Approaching rate limits
  Switch to gpt-6-luna for lower credit usage?

› 1. Switch to gpt-6-luna
  2. Keep current model
  3. Keep current model (never show again)

  enter select ·
  esc back
`
	if !RateLimitSwitchPromptOpen(screen) {
		t.Fatalf("wrapped footer should keep the prompt open:\n%s", screen)
	}
}

func TestCodex0157RateLimitSwitchPromptIsAChoiceScreenNotAQuotaHit(t *testing.T) {
	raw, err := os.ReadFile("../../../../crates/am-lifecycle/src/lifecycle/fixtures/codex-0.157-rate-limit-switch.txt")
	if err != nil {
		t.Fatal(err)
	}
	screen := string(raw)
	if !RateLimitSwitchPromptOpen(screen) {
		t.Fatal("0.157 rate-limit switch fixture should be an open prompt")
	}
	quoted := "⏺ Codex suggested this option:\n" + screen + "\n" + rateLimitComposer
	if RateLimitSwitchPromptOpen(quoted) {
		t.Error("quoted text outside the popup is not a live selector")
	}
}

func TestRateLimitFooterTrailingLines(t *testing.T) {
	if !rateLimitFooterOpen([]string{"enter select · esc back"}) {
		t.Error("single-line footer should count")
	}
	if rateLimitFooterOpen([]string{"enter select ·", "esc back", "› "}) {
		t.Error("a footer followed by the composer is not the open footer")
	}
	if !rateLimitFooterOpen([]string{"x", "enter select ·", "esc back"}) {
		t.Error("two-line footer at the end should count")
	}
	if rateLimitFooterOpen(nil) {
		t.Error("no lines is not an open footer")
	}
}
