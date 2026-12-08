package codexupdate

import (
	"strings"
	"testing"
	"unicode"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/composer"
)

const menuFixture = `╭─────────────────────────────────────────────╮
│ >_ OpenAI Codex (v0.154.0)                  │
│ model: gpt-5.6-luna   /model to change      │
╰─────────────────────────────────────────────╯

  ✨ Update available! 0.154.0 -> 0.155.1

  Release notes: https://github.com/openai/codex/releases/latest

› 1. Update now (runs ` + "`npm install -g @openai/codex`" + `)
  2. Skip
  3. Skip until next version

  Press enter to continue
`

const boxedFixture = `╭─────────────────────────────────────────────╮
│ >_ OpenAI Codex (v0.154.0)                  │
╰─────────────────────────────────────────────╯

  ✨ Update available! 0.154.0 -> 0.155.1
  Run sh -c 'curl -fsSL https://chatgpt.com/codex/install.sh | CODEX_NON_INTERACTIVE=1 sh' to update.

› Explain this codebase
`

func TestAWrappedPressEnterFooterStillMeansTheUpdateMenuIsOpen(t *testing.T) {
	screen := strings.Replace(menuFixture, "  Press enter to continue\n", "  Press enter to\n  continue\n", 1)
	if !UpdateMenuOpen(screen) {
		t.Fatalf("wrapped footer should keep the menu open:\n%s", screen)
	}
}

func TestOnlyAMenuThatIsBlockingTheComposerCountsAsOpen(t *testing.T) {
	if !UpdateMenuOpen(menuFixture) {
		t.Error("menu fixture should be open")
	}
	if UpdateMenuOpen(boxedFixture) {
		t.Error("非互動方框：底下就是輸入列")
	}
	var quoted strings.Builder
	for _, l := range composer.Lines(menuFixture) {
		quoted.WriteString("  > " + l + "\n")
	}
	quoted.WriteString("\n› \n")
	if UpdateMenuOpen(quoted.String()) {
		t.Error("對話裡引用選單：後面接著輸入列")
	}
	if UpdateMenuOpen("› 1. Continue\n  2. Cancel\n\n  Press enter to continue\n") {
		t.Error("其他啟動選單不算更新選單")
	}
	if UpdateMenuOpen("") {
		t.Error("empty screen is not an open menu")
	}
}

func TestAScrolledUpdateMenuStaysBlockedWhenItsBannerIsAboveTheCapture(t *testing.T) {
	var kept []string
	found := false
	for _, l := range composer.Lines(menuFixture) {
		if !found && strings.HasPrefix(strings.TrimLeftFunc(l, unicode.IsSpace), "› 1. Update now") {
			found = true
		}
		if found {
			kept = append(kept, l)
		}
	}
	partial := strings.Join(kept, "\n")
	if !UpdateMenuOpen(partial) {
		t.Error("更新橫幅捲出畫面後仍不能把 prompt 或 Enter 打進預設選項")
	}
}

func TestAnOlderQuotedUpdateMenuDoesNotMisclassifyANewStartupMenu(t *testing.T) {
	var earlier []string
	for _, l := range composer.Lines(menuFixture) {
		earlier = append(earlier, "  > "+l)
	}
	screen := "⏺ Earlier output quoted the update menu:\n" + strings.Join(earlier, "\n") +
		"\n\n› 1. Continue\n  2. Cancel\n\nPress enter to continue\n"
	if UpdateMenuOpen(screen) {
		t.Error("分類必須依照 footer 上方目前開著的選單，不能借舊引文的標題與選項")
	}
}
