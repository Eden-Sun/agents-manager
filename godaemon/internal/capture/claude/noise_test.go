package claude

import "testing"

func TestIsNoiseRecognisesTheFiveHourLeftStatusline(t *testing.T) {
	for _, row := range []string{
		"hunta | pt | SON5.5 H ctx 4% | 5h left 96%(rst 1h 53m) | 7d left 46%(rst 3d 5h) | F5 left 95%",
		"hunta | pt | SON5.5 H | 5h:96% | 7d:46%",
	} {
		if !IsNoise(row) {
			t.Errorf("IsNoise(%q) = false", row)
		}
	}
	if IsNoise("額度還有 5h left 96%，7d left 46%") {
		t.Error("reply mentioning 5h left counted as noise")
	}
}

func TestAReplyRowWithADotAndTheWordLeftIsNotChrome(t *testing.T) {
	for _, s := range []string{"還剩 · 3 tasks left", "Time left · about 5 minutes"} {
		if IsNoise(s) {
			t.Errorf("IsNoise(%q) = true", s)
		}
	}
	for _, s := range []string{
		"gpt-5.6-sol high · ~/p · Context 3% used · 5h 82% left · weekly 97% left",
		"· 5h 82% left · weekly 97% left",
	} {
		if !IsNoise(s) {
			t.Errorf("IsNoise(%q) = false", s)
		}
	}
}

func TestAReplyRowStartingWithStarOrDotIsNotASpinner(t *testing.T) {
	for _, s := range []string{"* 第一點", "* Returns the count of items"} {
		if IsNoise(s) {
			t.Errorf("IsNoise(%q) = true", s)
		}
	}
	for _, s := range []string{
		"* Cooking… (3s · ↓ 1.0k tokens)",
		"· Philosophising… (33m 33s · ↓ 94.9k tokens)",
		"✻ Crunched for 9s · done 11:35 PM",
	} {
		if !IsNoise(s) {
			t.Errorf("IsNoise(%q) = false", s)
		}
	}
}

func TestEveryPermissionModeRowIsNoiseButAPausedReplyRowIsNot(t *testing.T) {
	for _, row := range []string{
		"⏸ manual mode on · ← for agents",
		"⏸ manual mode on · ? for shortcuts",
		"⏸ plan mode on (shift+tab to cycle) · ← for agents",
		"⏵⏵ accept edits on (shift+tab to cycle) · ← for agents",
		"⏵⏵ bypass permissions on (shift+tab to cycle)",
	} {
		if !IsNoise(row) {
			t.Errorf("IsNoise(%q) = false", row)
		}
	}
	for _, s := range []string{
		"⏸ 暫停部署",
		"⏸ The manual mode on label is confusing here.",
		"⏸ plan mode on the left is still default",
		"⏸ Quoted status: plan mode on",
	} {
		if IsNoise(s) {
			t.Errorf("IsNoise(%q) = true", s)
		}
	}
}

func TestHintRowsAndCodexNoticesAreNoise(t *testing.T) {
	for _, s := range []string{
		"Claude Code v2.1.0",
		"Tip: use /help",
		"› Ask Codex to do anything",
		"You have 2 usage limit reset available. Run /usage to check.",
		"⏺ agents-md: no CLAUDE.md found; AGENTS.md loaded: AGENTS.md",
		"✔ Update installed · Restart to update",
		"current: 2.1.276 · latest: 2.1.277 ✔ Update installed · Restart to update",
		"────────────────────────────────",
		"▐▛███▜▌ Claude",
	} {
		if !IsNoise(s) {
			t.Errorf("IsNoise(%q) = false", s)
		}
	}
	for _, s := range []string{"", "正常的回覆文字", "current: 2.1.276"} {
		if IsNoise(s) {
			t.Errorf("IsNoise(%q) = true", s)
		}
	}
}

func TestSpinnerGlyphSet(t *testing.T) {
	for _, c := range []rune{'✻', '✢', '·', '*', '⠀', '⣿'} {
		if !IsSpinnerGlyph(c) {
			t.Errorf("IsSpinnerGlyph(%q) = false", c)
		}
	}
	for _, c := range []rune{'a', '❯', '⏺'} {
		if IsSpinnerGlyph(c) {
			t.Errorf("IsSpinnerGlyph(%q) = true", c)
		}
	}
}

func TestPromptEchoRowSkipsAMenuCursorAboveALowercaseFooter(t *testing.T) {
	menu := []string{"Which color?", "❯ 1. Red", "  2. Blue"}
	if row, ok := PromptEchoRow(menu); !ok || row != 1 {
		t.Fatalf("without a footer the cursor row reads as typed text: row=%d ok=%v", row, ok)
	}
	for _, footer := range []string{"Enter to select · ↑/↓ to navigate · Esc to cancel", "enter to select · ↑/↓ to navigate · esc to cancel"} {
		if row, ok := PromptEchoRow(append(append([]string{}, menu...), footer)); ok {
			t.Errorf("footer %q: menu cursor taken as the prompt echo on row %d", footer, row)
		}
	}
}
