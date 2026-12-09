package delivery

import (
	"os"
	"strings"
	"testing"
)

func fixture(t *testing.T, name string) string {
	t.Helper()
	b, err := os.ReadFile("testdata/" + name)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func withoutLinesContaining(s, needle string) string {
	var out []string
	for _, l := range strings.Split(s, "\n") {
		if !strings.Contains(l, needle) {
			out = append(out, l)
		}
	}
	return strings.Join(out, "\n")
}

func TestTheSecurityBannerBlocksTypingInPlainAndStyledReads(t *testing.T) {
	banner := fixture(t, "codex-0.159.3-security-setup-banner.txt")
	ansi := fixture(t, "codex-0.159.3-security-setup-banner.ansi")
	eq(t, BannerBlocksTyping(banner), true, "plain")
	eq(t, BannerBlocksTyping(ansi), true, "ansi")
	sparkled := strings.Replace(ansi, "\n\n\x1b[1m\x1b[36m", "\n\x1b[38;2;90;90;200m⠂\x1b[0m\n\x1b[1m\x1b[36m", 1)
	eq(t, sparkled != ansi, true, "particle placed")
	eq(t, BannerBlocksTyping(sparkled), true, "sparkled")
}

func TestAScreenWithoutAChoiceBannerIsNotBlocked(t *testing.T) {
	eq(t, BannerBlocksTyping("› Reply with PONG\n\n• PONG\n\n› \n\n  gpt-6.1-sol default · /tmp/x\n"), false, "plain")
	info := "• PONG\n\n\n  Heads up\n  Something changed on your account.\n\n  esc to dismiss · type to continue\n\n› Ask Codex to do anything\n"
	eq(t, BannerBlocksTyping(info), false, "info")
	quoted := "› 貼一下提醒的原文\n\n• 原文如下：\n  Keep using Daybreak mode\n  Press a number to choose · esc to dismiss · type to continue\n\n› Ask Codex to do anything\n"
	eq(t, BannerBlocksTyping(quoted), false, "quoted")
}

func TestHookReviewSnapshotAndColoredScreenAreOpen(t *testing.T) {
	eq(t, ReviewOpen(fixture(t, "codex-0.169.1-hooks-review.txt")), true, "plain")
	eq(t, ReviewOpen(fixture(t, "codex-0.169.1-hooks-review.ansi")), true, "ansi")
}

func TestAHookReviewHeadingQuotedInATranscriptIsNotOpen(t *testing.T) {
	eq(t, ReviewOpen("• 我剛才看到 Hooks need review 這個字樣，先不管它。\n\n› \n  gpt-5 · ~/project\n"), false, "quoted")
}

func TestHookReviewOptionsWithoutTheFooterAreNotOpen(t *testing.T) {
	eq(t, ReviewOpen(withoutLinesContaining(fixture(t, "codex-0.169.1-hooks-review.txt"), "enter confirm")), false, "no footer")
}

func TestTheWholeReviewBoxQuotedAboveALiveComposerIsNotOpen(t *testing.T) {
	plain := fixture(t, "codex-0.169.1-hooks-review.txt")
	ansi := fixture(t, "codex-0.169.1-hooks-review.ansi")
	eq(t, ReviewOpen(plain+"\n\n› Ask Codex to do anything\n\n  gpt-5 · ~/project\n"), false, "plain")
	eq(t, ReviewOpen(ansi+"\n\n› \n  gpt-5 · ~/project\n"), false, "ansi")
}

func TestTrailingBlankRowsKeepTheReviewOpenAndANormalComposerIsNot(t *testing.T) {
	eq(t, ReviewOpen(fixture(t, "codex-0.169.1-hooks-review.txt")+"\n\n   \n\n"), true, "blank tail")
	eq(t, ReviewOpen("• Done.\n\n› \n  gpt-5 · ~/project\n"), false, "normal")
}

func TestTheRealForkCwdPromptAndANarrowResumePromptAreOpen(t *testing.T) {
	eq(t, CwdPromptOpen(fixture(t, "codex-0.172-cwd-fork-prompt.txt")), true, "fork")
	eq(t, CwdPromptOpen(fixture(t, "codex-0.172-cwd-resume-narrow.txt")), true, "narrow")
}

func TestAColoredCwdPromptIsOpen(t *testing.T) {
	ansi := strings.NewReplacer(
		"Working directory · fork", "\x1b[1mWorking directory · fork\x1b[0m",
		"› 1.", "\x1b[36m› 1.\x1b[39m",
		"enter continue", "\x1b[2menter\x1b[22m continue",
	).Replace(fixture(t, "codex-0.172-cwd-fork-prompt.txt"))
	eq(t, CwdPromptOpen(ansi), true, "ansi")
}

func TestTheCwdPromptQuotedAboveALiveComposerIsNotOpen(t *testing.T) {
	fork := fixture(t, "codex-0.172-cwd-fork-prompt.txt")
	eq(t, CwdPromptOpen(fork+"\n› Ask Codex to do anything\n\n  gpt-5 · ~/project/wt\n"), false, "quoted")
}

func TestACwdHeadingWithoutTheFooterIsNotOpen(t *testing.T) {
	fork := fixture(t, "codex-0.172-cwd-fork-prompt.txt")
	eq(t, CwdPromptOpen(withoutLinesContaining(fork, "enter continue")), false, "no footer")
	eq(t, CwdPromptOpen("• 看到 Working directory · fork 的選單\n\n› \n  gpt-5 · ~/project\n"), false, "quoted heading")
}

func TestOtherCodexMenusAreNotTheCwdPrompt(t *testing.T) {
	eq(t, CwdPromptOpen(fixture(t, "codex-0.155-update-menu.txt")), false, "update menu")
	eq(t, CwdPromptOpen(fixture(t, "codex-0.169.1-hooks-review.txt")), false, "hooks review")
	eq(t, CwdPromptOpen("• Done.\n\n› \n  gpt-5 · ~/project\n"), false, "normal")
}

func TestQueuedFollowupAboveTheComposerIsDetectedButOldOnesAreNot(t *testing.T) {
	queued := "• Working\n\n  Queued follow-up inputs\n  ↳ next question\n\n› \n  gpt-5 · ~/p\n"
	eq(t, CodexHasQueuedFollowup(queued), true, "queued")
	eq(t, CodexHasQueuedFollowup("• Done\n\n› \n  gpt-5 · ~/p\n"), false, "none")
	eq(t, CodexHasQueuedFollowup("  Queued follow-up inputs\n  no rows\n\n› \n  gpt-5 · ~/p\n"), false, "header only")
}
