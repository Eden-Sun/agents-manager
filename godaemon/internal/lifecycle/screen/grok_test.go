package screen

import "testing"

func TestGrokWelcomeBranchRowRequiresItsGlyphAndACwd(t *testing.T) {
	for _, row := range []string{" main ~/project/agents-manager", " feature/cache /tmp/project with spaces", " HEAD /"} {
		if !isGrokNoise(row) {
			t.Fatalf("header not recognized: %q", row)
		}
	}
	for _, row := range []string{"main ~/project/agents-manager", " main is the default branch", " main", "按 ctrl+u 清除"} {
		if isGrokNoise(row) {
			t.Fatalf("normal content hidden: %q", row)
		}
	}
}

func TestGrokBannerAndFooterAreChromeButProseIsNot(t *testing.T) {
	for _, row := range []string{"Grok Build  1.0.13", "Worked for 3.6s", "◆ Thought for 0.1s", "  Shortcuts Ctrl+.", "  Esc to interrupt    Shortcuts Ctrl+.", "  /tmp/ws      15K / 500K", "  Shift+Tab:mode  │  Ctrl+x:shortcuts", "  Shift+Tab:mode  │  Ctrl+c:cancel  │  Ctrl+x:shortcuts", "Hooks loaded with 1 error. See /hooks or grok inspect.", "   Hooks loaded with 2 errors. See /hooks or grok inspect."} {
		if !isGrokNoise(row) {
			t.Fatalf("chrome not recognized: %q", row)
		}
	}
	for _, row := range []string{"Grok Build 是 xAI 的終端 agent。", "Worked for three days on this feature.", "Shortcuts Ctrl+. opens the list of key bindings.", "Hooks loaded with 1 error, which I fixed in the config."} {
		if isGrokNoise(row) {
			t.Fatalf("prose hidden: %q", row)
		}
	}
}
