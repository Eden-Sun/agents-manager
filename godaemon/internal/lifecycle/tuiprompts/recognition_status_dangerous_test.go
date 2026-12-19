package tuiprompts

import (
	"fmt"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/composer"
)

func TestTrustPromptsAreAnswerableAndNotIdle(t *testing.T) {
	ansi := mustFixture("testdata/claude-2.1.326-trust.ansi")
	plain := composer.StripANSI(ansi)
	if !strings.Contains(plain, "Quick safety check") {
		t.Fatalf("plain trust prompt missing title:\n%s", plain)
	}
	if !ScreenHasAnswerablePrompt(plain) {
		t.Errorf("2.1.326 trust prompt should be answerable:\n%s", plain)
	}
	if !ScreenHasAnswerablePrompt(ansi) {
		t.Error("styled read of the 2.1.326 trust prompt should be answerable too")
	}
	if ComposerIsIdle(splitLines(plain)) {
		t.Error("trust prompt holds the composer, it is not an empty row")
	}
}

func TestClaudeTrustPromptsAreAnswerableNotPermissionNotIdle(t *testing.T) {
	for _, file := range []string{"testdata/claude-2.1.331-trust-24rows.txt", "testdata/claude-2.1.353-trust.txt"} {
		plain := mustFixture(file)
		if !ScreenHasAnswerablePrompt(plain) {
			t.Errorf("%s: trust prompt should be answerable:\n%s", file, plain)
		}
		if _, ok := PermissionPrompt(plain); ok {
			t.Errorf("%s: trust prompt is not a permission prompt", file)
		}
		if IsClaudeStartupDialog(plain) {
			t.Errorf("%s: trust prompt is not one of the startup dialogs", file)
		}
		if ComposerIsIdle(splitLines(plain)) {
			t.Errorf("%s: trust prompt holds the composer, it is not an empty row", file)
		}
	}
}

func TestClaude2331ShortTerminalAddDirFrameIsAnswerable(t *testing.T) {
	plain := mustFixture("testdata/claude-2.1.331-add-dir-24rows.txt")
	if !ScreenHasAnswerablePrompt(plain) {
		t.Errorf("add-dir frame should be answerable:\n%s", plain)
	}
	if AwaitsMenuChoice(plain) {
		t.Error("add-dir frame has no numbered menu")
	}
}

func TestAutoModeOfferWithCursorOnNoIsAnsweredWithEnterOnly(t *testing.T) {
	cursorOnNo := strings.Replace(autoMode, "│ ❯ Yes, set auto mode", "│   Yes, set auto mode", 1)
	cursorOnNo = strings.Replace(cursorOnNo, "│   No, keep bypass", "│ ❯ No, keep bypass", 1)
	if cursorOnNo == autoMode {
		t.Fatal("replacement did not apply")
	}
	if !IsAutoModeOffer(cursorOnNo) {
		t.Errorf("auto mode offer with cursor on No should be recognised:\n%s", cursorOnNo)
	}
	if !ScreenHasAnswerablePrompt(cursorOnNo) {
		t.Error("auto mode offer should be answerable")
	}
	if got := AutoModeOfferKeys(cursorOnNo); strings.Join(got, ",") != "Enter" {
		t.Errorf("keys with cursor on No = %q, want [Enter]", got)
	}
	if got := AutoModeOfferKeys(autoMode); strings.Join(got, ",") != "Down,Enter" {
		t.Errorf("keys with cursor on Yes = %q, want [Down Enter]", got)
	}
}

func TestCodexScrolledChoiceListWithPageHintIsAnswerable(t *testing.T) {
	scrolled := "  Which option should we use?\n\n  4. Option four\n  5. Option five\n› 6. Option six\n  7. Option seven\n  8. Option eight\n\n  enter select · PageUp/PageDown scroll · esc back\n"
	if !ScreenHasAnswerablePrompt(scrolled) {
		t.Errorf("scrolled choice list should be answerable:\n%s", scrolled)
	}
	if !hasPromptCue(normLine("  enter select · PgUp/PgDn scroll")) {
		t.Error("PgUp/PgDn scroll hint should be a prompt cue")
	}
	if !hasPromptCue(normLine("  PageUp and PageDown to scroll")) {
		t.Error("PageUp and PageDown hint should be a prompt cue")
	}
	if hasPromptCue(normLine("  press PageDown to scroll the docs")) {
		t.Error("a lone key name in prose is not an answer hint")
	}
}

func TestSwitchModelConfirmationIsRecognised(t *testing.T) {
	if !IsSwitchModelDialog(switchModel) {
		t.Error("switch model confirmation should be recognised")
	}
	quoted := fmt.Sprintf("%s\n%s─────\n❯\n─────\n  tony. | agents-manager | Fable 5.1 31%% | 5h:96%%\n  ⏵⏵ bypass permissions on\n",
		switchModel, strings.Repeat("⏺ Bash(cargo test)\n  ⎿  ok\n", 8))
	if IsSwitchModelDialog(quoted) {
		t.Error("quoted switch model confirmation is not a dialog")
	}
	for name, s := range map[string]string{"survey": survey, "permission": permission, "empty": ""} {
		if IsSwitchModelDialog(s) {
			t.Errorf("%s is not a switch model dialog", name)
		}
	}
}

func TestUpdateNoticeIsReadOffTheStatusLine(t *testing.T) {
	if got, ok := UpdateNotice(updateNotice); !ok || got != UpdateNoticeText {
		t.Errorf("UpdateNotice(status line) = %q, %v", got, ok)
	}
	if got, ok := UpdateNotice("│ ✔ Update      │\n│ installed ·   │\n│ Restart to    │\n│ update        │\n"); !ok || got != UpdateNoticeText {
		t.Errorf("wrapped UpdateNotice = %q, %v", got, ok)
	}
	if _, ok := UpdateNotice("✔ Update installed"); ok {
		t.Error("half of the notice is not the notice")
	}
	if _, ok := UpdateNotice("restart to update the docs"); ok {
		t.Error("prose is not the notice")
	}
	if _, ok := UpdateNotice(survey); ok {
		t.Error("survey is not the notice")
	}
	quoted := "  tooltip 寫原句 `Update installed · Restart to update` 與…\n" +
		strings.Repeat("⏺ Bash(git commit -m \"…\")\n  ⎿  cff77fc docs(goals): plan…\n", 4) +
		strings.Repeat("─", 20) + "\n" + strings.Repeat("─", 20) + "\n❯\n" +
		strings.Repeat("─", 20) + "\n  tony. | agents-manager | Fable 5.1 31% | 5h:96%\n  ⏵⏵ bypass permissions on (shift+tab to cycle)\n"
	if _, ok := UpdateNotice(quoted); ok {
		t.Error("quoted notice in a reply is not the status line")
	}
	if _, ok := UpdateNotice(""); ok {
		t.Error("empty screen has no notice")
	}
}

func TestTheAutoModeOfferIsRecognisedAndQuotesAreNot(t *testing.T) {
	if !IsAutoModeOffer(autoMode) {
		t.Error("auto mode offer should be recognised")
	}
	quoted := "⏺ 2.1.278 的框長這樣：\n  Yes, set auto mode as my default permission mode\n  No, keep bypass permissions\n" + idleClaude
	if IsAutoModeOffer(quoted) {
		t.Error("quoted auto mode offer is not the offer")
	}
	if IsAutoModeOffer(switchModel) || IsAutoModeOffer(permission) {
		t.Error("other dialogs are not the auto mode offer")
	}
}

func TestTheOnboardingThemePageCountsAsStuckAtLoginNotADialogToAnswer(t *testing.T) {
	if !IsOnboardingTheme(onboardingTheme) {
		t.Error("real onboarding theme page should be recognised")
	}
	if IsLoginMenu(onboardingTheme) {
		t.Error("onboarding theme page is not the login menu")
	}
	if IsOnboardingTheme("⏺ run /theme to choose the text style that looks best with your terminal\n❯\n") {
		t.Error("prose mention is not the page")
	}
	if IsAutoModeOffer(onboardingTheme) {
		t.Error("onboarding theme page is not the auto mode offer")
	}
}

func TestTheOnboardingPageIsStillRecognisedWhenTheBottomGrows(t *testing.T) {
	for _, extra := range []int{4, 8, 16} {
		var hints strings.Builder
		for i := 0; i < extra; i++ {
			fmt.Fprintf(&hints, "  hint line %d\n", i)
		}
		grown := onboardingTheme + "\n" + hints.String()
		if !IsOnboardingTheme(grown) {
			t.Errorf("bottom grown by %d rows should still be recognised", extra)
		}
	}
}

func TestAQuoteWithToolOutputBelowItIsNotTheMenuEvenWithAWiderWindow(t *testing.T) {
	below := strings.Repeat("  ⏺ Bash(cargo test)\n  ⎿  running…\n", 12)
	quoted := strings.Split(reportQuotingOnboarding, "0 tokens")[0] + "\n" + below
	if IsOnboardingTheme(quoted) {
		t.Error("tool output below a quote means the quote is not the open menu")
	}
	if IsLoginMenu(quoted) {
		t.Error("tool output below a quote means the quote is not the login menu")
	}
	if !IsOnboardingTheme(onboardingTheme) {
		t.Error("the real page should still be recognised")
	}
}

func TestAReportThatQuotesTheOnboardingPageIsNotThePage(t *testing.T) {
	if IsOnboardingTheme(reportQuotingOnboarding) {
		t.Error("report quoting the page is not the page")
	}
	if IsLoginMenu(reportQuotingOnboarding) {
		t.Error("report quoting the page is not the login menu")
	}
	quotedLogin := "⏺ 登入選單長這樣：\n  Select login method:\n  ❯ 1. Claude account with subscription · Pro, Max\n    2. Anthropic Console account · API usage billing\n" + idleClaude
	if IsLoginMenu(quotedLogin) {
		t.Error("quoted login menu over an idle composer is not the menu")
	}
	farAbove := strings.Split(reportQuotingOnboarding, "0 tokens")[0] + "\n" + strings.Repeat("  ⏺ Bash(cargo test)\n  ⎿  running…\n", 12)
	if IsOnboardingTheme(farAbove) {
		t.Error("quoted page with tool output below is not the page")
	}
}

func TestTheDangerousRmPromptIsRecognisedWithItsTarget(t *testing.T) {
	rm, ok := DangerousRmPrompt(dangerousRm)
	if !ok {
		t.Fatal("2.1.281 real dangerous rm screen should be recognised")
	}
	if rm.Warning != "Dangerous rm operation on statically-unresolvable target: command substitution output" {
		t.Errorf("warning = %q", rm.Warning)
	}
	if rm.Target != "command substitution output" {
		t.Errorf("target = %q", rm.Target)
	}
	cmd := rm.Command
	if !strings.HasPrefix(cmd, "rm -rf $(cat /private/tmp/") || !strings.HasSuffix(cmd, "zz-nonexistent)/*") {
		t.Errorf("command = %q", cmd)
	}
	if strings.Contains(cmd, "will automatically deny") {
		t.Errorf("countdown line is not the command: %q", cmd)
	}

	m12, ok := DangerousRmPrompt(dangerousRmM12)
	if !ok {
		t.Fatal("m12 dangerous rm screen should be recognised")
	}
	if m12.Target != "/Users/…/web/docs/screenshots/pin-3rows/*" {
		t.Errorf("m12 target = %q", m12.Target)
	}
	if m12.Command != "" {
		t.Errorf("m12 command = %q, want none", m12.Command)
	}

	variable, ok := DangerousRmPrompt(dangerousRmVariable)
	if !ok {
		t.Fatal("variable path screen should be recognised")
	}
	if variable.Target != `"$D"/* in `+"`rm -f \"$D\"/*`" {
		t.Errorf("variable target = %q", variable.Target)
	}
	if variable.Command != "D=$(cat /tmp/.origin_dir); P=northwinds-com-tw\nshred -u \"$D\"/origin.key 2>/dev/null || rm -f \"$D\"/*; rmdir \"$D\" 2>/dev/null" {
		t.Errorf("variable command = %q", variable.Command)
	}

	one, ok := DangerousRmPrompt(dangerousRmOneRow)
	if !ok {
		t.Fatal("one-row dangerous rm screen should be recognised")
	}
	if one.Target != "command substitution output" {
		t.Errorf("one-row target = %q", one.Target)
	}
	if one.Command != `rm -rf "$(echo tmpdir2)"` {
		t.Errorf("one-row command = %q", one.Command)
	}
}

func parentScreenWithTyped(typed string) string {
	rule := strings.Repeat("─", 96)
	lines := strings.Split(typed, "\n")
	first := lines[0]
	var rest strings.Builder
	for _, l := range lines[1:] {
		rest.WriteString("  " + l + "\n")
	}
	return "● earlier reply\n\n✻ Worked for 3s · done 7:21 PM\n\n" + rule + "\n❯ " + first + "\n" + rest.String() + rule +
		"\n  mg1 | agents-manager | Opus 5 31%\n  ⏵⏵ bypass permissions on\n"
}

func TestClaude2326ScreenSnapshotsAnswerability(t *testing.T) {
	if ScreenHasAnswerablePrompt(emptyPromptHint) {
		t.Error("empty prompt hint screen should not have an answerable prompt")
	}
	if composer.BoxStateFor("claude", emptyPromptHint) != composer.BoxNonEmpty {
		t.Error("無 ANSI 的提示文字視為有字")
	}
	if ScreenHasAnswerablePrompt(queuedPrompt) {
		t.Error("Queued 提示不是 answerable confirmation prompt")
	}
	if !ScreenHasAnswerablePrompt(trustPrompt) {
		t.Error("trust prompt with settings list and ⚠ should be awaiting confirmation")
	}
	if !ScreenHasAnswerablePrompt(planCard) {
		t.Error("two-choice plan approval card should be awaiting confirmation")
	}
	if got, ok := PermissionPrompt(planCard); !ok || got != "Plan" {
		t.Errorf("plan card PermissionPrompt = %q, %v; want Plan", got, ok)
	}
	if !IsPlanApprovalDialog(planCard) {
		t.Error("plan card should be a plan approval dialog")
	}
	symbols := "⚠ Switch model?\n❯ 1. Yes, switch to Opus 4.8\n  2. No, go back\n"
	if !ScreenHasAnswerablePrompt(symbols) {
		t.Error("switch model with ⚠ prefix should be awaiting confirmation")
	}
	if !IsSwitchModelDialog(symbols) {
		t.Error("switch model with ⚠ prefix should be a switch model dialog")
	}
}
