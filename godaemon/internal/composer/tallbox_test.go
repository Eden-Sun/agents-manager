package composer

import (
	"fmt"
	"strings"
	"testing"
)

func tallScreenFixture(lines int) (string, string) {
	var text strings.Builder
	for i := 1; i <= lines; i++ {
		fmt.Fprintf(&text, "逐字稿第 %d 行：與會者討論專案進度與下週分工，記錄原文不作摘要。\n", i)
	}
	all := strings.Split(strings.TrimRight(text.String(), "\n"), "\n")
	var screen strings.Builder
	for _, l := range all[len(all)-40:] {
		screen.WriteString("  " + l + "\n")
	}
	screen.WriteString(strings.Repeat("─", 45) + "\n")
	screen.WriteString("  user. | web | 5h:53% | 7d:95%\n")
	return screen.String(), text.String()
}

func TestTallBoxHoldsTailOnlyForAClaudeBoxWhoseTopIsOffScreen(t *testing.T) {
	screen, text := tallScreenFixture(300)
	if !TallBoxHoldsTail("claude", screen, text) {
		t.Fatal("tail of our text in a tall box")
	}
	if TallBoxHoldsTail("codex", screen, text) || TallBoxHoldsTail("agy", screen, text) {
		t.Fatal("other harnesses keep their own readers")
	}
	if TallBoxHoldsTail("claude", screen, "完全不同的另一段訊息，沒有出現在畫面上的任何內容，用來確認不會誤判。") {
		t.Fatal("unrelated text")
	}
	if TallBoxHoldsTail("claude", screen, "短") {
		t.Fatal("text too short to tell apart")
	}
	withTop := "────────────\n❯ 第一行\n  第二行\n────────────\n  user | web\n"
	if TallBoxHoldsTail("claude", withTop, "第一行\n第二行") {
		t.Fatal("a visible top border or marker is the ordinary reader's job")
	}
	if TallBoxHoldsTail("claude", "", text) {
		t.Fatal("empty screen")
	}
}

func TestHoldsPromptFindsATallClaudeBoxWhoseTopIsOffScreen(t *testing.T) {
	screen, text := tallScreenFixture(300)
	if !HoldsPrompt("claude", screen, text) {
		t.Fatal("the shared helper must see our tall draft")
	}
	if HoldsPrompt("claude", screen, "完全不同的另一段訊息，沒有出現在畫面上的任何內容，用來確認不會誤判。") {
		t.Fatal("unrelated text")
	}
}

func TestTallBoxHoldsTailNeedsOurTextBelowTheRuleNotJustSomeRules(t *testing.T) {
	screen, text := tallScreenFixture(300)
	if TallBoxHoldsTail("claude", screen, strings.Repeat("完全不同的字", 20)) {
		t.Fatal("unrelated text")
	}
	if !TallBoxHoldsTail("claude", "────────\n第一行的舊歷史\n────────\n"+screen, text) {
		t.Fatal("our tall box below an older rule")
	}
	if TallBoxHoldsTail("claude", "────────\n逐字稿第 1 行另外一段\n"+strings.Repeat("─", 40)+"\n  user | web\n", text) {
		t.Fatal("a rule and an unrelated row right above the bottom rule")
	}
}
