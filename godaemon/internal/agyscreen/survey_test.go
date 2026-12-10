package agyscreen

import (
	"strings"
	"testing"
)

func TestFeedbackSurveySpanFindsTheBottomSurvey(t *testing.T) {
	screen := "❯ 幫我查\n● 結果如下\n─────\nHow's the CLI experience so far?\n[1] Good  [2] Fine  [3] Bad  [0] Skip\n? for shortcuts\n"
	top, bottom, ok := FeedbackSurveySpan(screen)
	if !ok || top != 3 || bottom != 4 {
		t.Errorf("FeedbackSurveySpan = (%d, %d, %v), want (3, 4, true)", top, bottom, ok)
	}
}

func TestFeedbackSurveySpanIgnoresASurveyFollowedByReply(t *testing.T) {
	screen := "How's the CLI experience so far?\n[1] Good  [2] Fine  [3] Bad  [0] Skip\n● 好的，接著跑測試\n"
	if _, _, ok := FeedbackSurveySpan(screen); ok {
		t.Error("survey followed by reply text counted as a span")
	}
}

func want(t *testing.T, got, w bool, msg string) {
	t.Helper()
	if got != w {
		t.Errorf("%s: got %v, want %v", msg, got, w)
	}
}

func TestFeedbackSurveyIsToldFromQuotedText(t *testing.T) {
	survey := " How's the CLI experience so far? Help us improve:\n [1] Good  [2] Fine  [3] Bad  [0] Skip\n? for shortcuts      Gemini 4 Neon · high\n"
	want(t, FeedbackSurveyOpen(survey), true, "survey")
	top, bottom, ok := FeedbackSurveySpan(survey)
	want(t, ok && top == 0 && bottom == 1, true, "span (0, 1)")
	underBanner := "❯ 幫我查\n⚠ Individual quota reached. Resets in\n13m11s.\n How’s the CLI experience so far? Help us improve:\n [1] Good  [2] Fine  [3] Bad  [0] Skip\n? for shortcuts\n"
	top, bottom, ok = FeedbackSurveySpan(underBanner)
	want(t, ok && top == 3 && bottom == 4, true, "span (3, 4)")
	quotedThenComposer := "❯ 幫我查\n你看到的是：\n How's the CLI experience so far? Help us improve:\n [1] Good  [2] Fine  [3] Bad  [0] Skip\n─────────────────────\n>\n─────────────────────\n? for shortcuts\n"
	want(t, FeedbackSurveyOpen(quotedThenComposer), false, "quoted then composer")
	quotedThenProse := "How's the CLI experience so far? Help us improve:\n [1] Good  [2] Fine  [3] Bad  [0] Skip\n我剛剛把問卷原樣貼給你。\n"
	want(t, FeedbackSurveyOpen(quotedThenProse), false, "quoted then prose")
	prose := "The survey asks How's the CLI experience so far? and [0] Skip is one choice.\nmore\n"
	want(t, FeedbackSurveyOpen(prose), false, "prose")
	want(t, FeedbackSurveyOpen("[1] Good  [2] Fine  [3] Bad  [0] Skip\n? for shortcuts\n"), false, "no question")
}

func TestShortcutsHelpIsToldFromTheComposer(t *testing.T) {
	help := " Keyboard Shortcuts\n > /   Open slash commands\n  [1-14 of 27 items]\n Keyboard: ↑/↓ Navigate  ←/→ Switch View  esc Close\n"
	want(t, ShortcutsHelpOpen(help), true, "help")
	want(t, ShortcutsHelpOpen("──────\n>\n──────\n ? for shortcuts      Gemini 4 Neon · high\n"), false, "composer")
	want(t, ShortcutsHelpOpen("Keyboard: ↑/↓ Navigate  esc Close\nmore\nmore\nmore\nmore\n"), false, "footer scrolled up")
	real := "Antigravity CLI   general    commands    shortcuts   (←/→ or tab to cycle)\nKeyboard Shortcuts\n  /keybindings to customize\n\n> /                               Open slash commands\n  \\ + enter                       Insert newline fallback\nKeyboard: ↑/↓ Navigate  ←/→ Switch View  esc Close\n"
	want(t, ShortcutsHelpOpen(real), true, "real")
}

func TestOtherOverlaysWithTheSameFooterAreNotTheShortcutsHelp(t *testing.T) {
	models := "  Effort  ◂      ●━━━━━━━━━━●━━━━━━━━━━◉──────────○      ▸\n                low      medium      high       xhigh\n  [1-1 of 9 items]\nKeyboard: ↑/↓ Navigate  ←/→ Effort  enter Select  esc Go Back\n"
	want(t, ShortcutsHelpOpen(models), false, "models")
	picker := "Select a model\n> Gemini 4 Neon\n  Gemini 4 Argon\nKeyboard: ↑/↓ Navigate  enter Select  esc Close\n"
	want(t, ShortcutsHelpOpen(picker), false, "picker")
	titleFarUp := "Keyboard Shortcuts\n" + strings.Repeat("row\n", 40) + "Keyboard: ↑/↓ Navigate  esc Close\n"
	want(t, ShortcutsHelpOpen(titleFarUp), false, "title far up")
}

func TestALoneZeroInTheComposerIsAStraySurveyAnswer(t *testing.T) {
	const rule = "────────────────────────────────────────"
	want(t, StrayZeroAfter(" Gemini 4 Neon\n"+rule+"\n> 0\n"+rule+"\n? for shortcuts\n", ""), true, "lone 0")
	want(t, StrayZeroAfter(" Gemini 4 Neon\n"+rule+"\n>\n"+rule+"\n? for shortcuts\n", ""), false, "empty")
	want(t, StrayZeroAfter(" Gemini 4 Neon\n"+rule+"\n> 10\n"+rule+"\n", ""), false, "10")
	want(t, StrayZeroAfter(" Gemini 4 Neon\n"+rule+"\n> 0 items\n"+rule+"\n", ""), false, "0 items")
	want(t, StrayZeroAfter(" Gemini 4 Neon\n"+rule+"\n> 幫我查0\n"+rule+"\n", "幫我查"), true, "typed then 0")
	want(t, StrayZeroAfter(" Gemini 4 Neon\n"+rule+"\n> 幫我查\n"+rule+"\n", "幫我查"), false, "typed only")
}

func TestASurveyNeedsTheSkipAndTwoAnswers(t *testing.T) {
	foot := "? for shortcuts      Gemini 4 Neon · high\n"
	want(t, FeedbackSurveyOpen(" How's the CLI experience so far?\n [1] Good  [2] Fine  [3] Bad  [0] Skip\n"+foot), true, "full survey")
	want(t, FeedbackSurveyOpen(" How's the CLI experience so far?\n [1] Good  [2] Fine  [3] Bad\n"+foot), false, "no skip")
	want(t, FeedbackSurveyOpen(" How's the CLI experience so far?\n [1] Good  [0] Skip\n"+foot), false, "one answer")
	want(t, FeedbackSurveyOpen(" How's the CLI experience so far?\n [1] Good  [3] Bad  [0] Skip\n"+foot), true, "two answers")
}
