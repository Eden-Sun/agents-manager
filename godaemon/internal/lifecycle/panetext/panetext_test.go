package panetext

import (
	"testing"
)

func TestEveryClassTheCLIStripsIsRemoved(t *testing.T) {
	for _, tc := range []struct{ why, in string }{
		{"零寬空白 U+200B", "a\u200bb"},
		{"ZWNJ U+200C", "a\u200cb"},
		{"LRM U+200E", "a\u200eb"},
		{"RLO U+202E", "a\u202eb"},
		{"word joiner U+2060", "a\u2060b"},
		{"BOM U+FEFF", "\ufeffab"},
		{"soft hyphen U+00AD", "a\u00adb"},
		{"tag 字元 U+E0041", "a\U000e0041b"},
		{"C0 控制字元 BEL", "a\u0007b"},
		{"C1 控制字元 U+0080", "a\u0080b"},
		{"DEL", "a\u007fb"},
	} {
		if got := ForPane("claude", tc.in); got != "ab" {
			t.Errorf("%s: got %q", tc.why, got)
		}
	}
}

func TestTerminalEscapeSequencesAreRemovedWhole(t *testing.T) {
	cases := map[string]string{
		"看\x1b[31m紅字\x1b[0m完":                     "看紅字完",
		"\x1b]0;title\x07內容":                      "內容",
		"\x1b]8;;https://x\x1b\\連結\x1b]8;;\x1b\\": "連結",
		"a\u009b1;2Hb":                            "ab",
		"尾巴\x1b":                                  "尾巴",
	}
	for in, want := range cases {
		if got := ForPane("claude", in); got != want {
			t.Errorf("ForPane(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestLineBreaksBecomeNewlines(t *testing.T) {
	if got := ForPane("claude", "a\r\nb\rc\u000bd\u000ce\u0085f g h"); got != "a\nb\nc\nd\ne\nf\ng\nh" {
		t.Fatalf("got %q", got)
	}
}

func TestOrdinaryTextIsUntouched(t *testing.T) {
	for _, s := range []string{"第一行\n\t第二行", "日本語とかな、한국어", "👍 🎉 🙂", "全形：「引號」、句號。", "plain ascii ~!@#$%^&*()"} {
		if got := ForPane("claude", s); got != s {
			t.Errorf("changed %q to %q", s, got)
		}
	}
}

func TestContextKeptByCLIIsRemovedTooAndKeycapKeepsU20E3(t *testing.T) {
	if got := ForPane("claude", "👨\u200d👩\u200d👧"); got != "👨👩👧" {
		t.Errorf("family: %q", got)
	}
	if got := ForPane("claude", "❤️"); got != "❤" {
		t.Errorf("heart: %q", got)
	}
	if got := ForPane("claude", "1️⃣"); got != "1⃣" {
		t.Errorf("keycap: %q", got)
	}
	if got := ForPane("claude", "🏴\U000e0067\U000e0062\U000e0065\U000e006e\U000e0067\U000e007f"); got != "🏴" {
		t.Errorf("flag: %q", got)
	}
	if got := ForPane("claude", "👍🏽"); got != "👍🏽" {
		t.Errorf("skin tone: %q", got)
	}
}

func TestCleaningIsAFixedPoint(t *testing.T) {
	dirty := "a\u200b\x1b[1mb\x1b[0m\r\nc\ufeff👨\u200d👩"
	once := ForPane("claude", dirty)
	for _, c := range once {
		if ClaudeStrips(c) && c != '\n' && c != '\t' {
			t.Fatalf("left a strippable rune in %q", once)
		}
	}
	if ForPane("claude", once) != once {
		t.Fatalf("not a fixed point: %q", once)
	}
}

func TestOtherKindsAreLeftAlone(t *testing.T) {
	s := "a\u200bb\x1b[31mc"
	if ForPane("codex", s) != s || ForPane("grok", s) != s {
		t.Fatal("codex and grok prompts must be untouched")
	}
}

func TestAllInvisiblePromptLeavesNothing(t *testing.T) {
	if !NothingLeft("\u200b\ufeff", ForPane("claude", "\u200b\ufeff")) {
		t.Fatal("all-invisible prompt should leave nothing")
	}
	if NothingLeft("", "") {
		t.Fatal("empty original is not this rule")
	}
	if NothingLeft("a\u200b", "a") {
		t.Fatal("visible text left")
	}
}

func TestReviewNoticeIsRecognised(t *testing.T) {
	if !InvisibleReviewNotice("❯ 清過的字\n────\n  Removed 1 invisible character · review and press Enter to send\n") {
		t.Error("single notice not recognised")
	}
	if !InvisibleReviewNotice("  Removed 3 invisible characters · review and press Enter to send") {
		t.Error("plural notice not recognised")
	}
	if InvisibleReviewNotice("  Removed 3 invisible characters · nothing left to send") {
		t.Error("empty box must not match")
	}
	if InvisibleReviewNotice("⏺ 我會 review and press Enter to send 那個按鈕") {
		t.Error("missing 'invisible character' must not match")
	}
}

func TestReviewNoticeIsRecognisedWithALowercaseKeyHint(t *testing.T) {
	if !InvisibleReviewNotice("  Removed 1 invisible character · review and press enter to send") {
		t.Error("lowercase key hint not recognised")
	}
}
