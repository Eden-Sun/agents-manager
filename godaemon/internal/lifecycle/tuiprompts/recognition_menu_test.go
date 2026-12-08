package tuiprompts

import (
	"fmt"
	"os"
	"strings"
	"testing"
)

func TestChangeEffortConfirmationIsRecognised(t *testing.T) {
	if !IsSwitchModelDialog(changeEffort) {
		t.Error("change effort confirmation should be recognised")
	}
	quoted := fmt.Sprintf("%s\n%s─────\n❯\n─────\n  tony. | agents-manager | Opus 5 | 5h:96%%\n", changeEffort, strings.Repeat("⏺ Bash(cargo test)\n  ⎿  ok\n", 8))
	if IsSwitchModelDialog(quoted) {
		t.Error("quoted effort dialog is not a dialog")
	}
}

func TestCodex0157ModelMigrationIsAUserChoicePrompt(t *testing.T) {
	screen := mustRustFixture("../../../../crates/am-lifecycle/src/lifecycle/fixtures/codex-0.157-model-migration.txt")
	if !IsCodexModelMigrationPrompt(screen) {
		t.Fatal("0.157 model migration should be a user choice prompt")
	}
	quoted := "⏺ Model migration screen:\n" + screen + "\n────────\n›\n"
	if IsCodexModelMigrationPrompt(quoted) {
		t.Error("an assistant quote followed by a composer is not a modal")
	}
	noFooter := strings.Replace(screen, "enter/esc confirm · ctrl+c quit", "", 1)
	if IsCodexModelMigrationPrompt(noFooter) {
		t.Error("the migration copy alone is not a prompt")
	}
}

func TestCodex0166SafetyRecoursePickerIsAnOpenMenuNotAnIdleComposer(t *testing.T) {
	picker := mustRustFixture("../../../../crates/am-lifecycle/src/lifecycle/fixtures/codex-upstream-safety-recourse-picker.txt")
	if ComposerIsIdle(splitLines(picker)) {
		t.Error("picker is not an idle composer")
	}
	if !AwaitsMenuChoice(picker) {
		t.Error("picker should await a menu choice")
	}
	if !ScreenHasAnswerablePrompt(picker) {
		t.Error("picker should be answerable")
	}
	notice := mustRustFixture("../../../../crates/am-lifecycle/src/lifecycle/fixtures/codex-upstream-safety-block-notice.txt")
	full := notice + "\n• Finding an explanation and safer ways to continue…\n\n" + picker
	if !AwaitsMenuChoice(full) {
		t.Error("picker after the safety notice should await a menu choice")
	}
	if !ScreenHasAnswerablePrompt(full) {
		t.Error("picker after the safety notice should be answerable")
	}
	quoted := "⏺ 畫面：\n" + picker + "\n────────\n›\n"
	if AwaitsMenuChoice(quoted) {
		t.Error("quoted picker above an empty composer is not open")
	}
}

func TestAWrappedMigrationFooterIsStillThePrompt(t *testing.T) {
	screen := strings.Replace(mustRustFixture("../../../../crates/am-lifecycle/src/lifecycle/fixtures/codex-0.157-model-migration.txt"),
		"  enter/esc confirm · ctrl+c quit", "  enter/esc confirm ·\n  ctrl+c quit", 1)
	if !IsCodexModelMigrationPrompt(screen) {
		t.Errorf("wrapped migration footer should still be the prompt:\n%s", screen)
	}
}

func TestAReportQuotingTheDialogIsNotADialog(t *testing.T) {
	if IsSwitchModelDialog(quotedReport) {
		t.Error("quoted report is not a dialog")
	}
	src, err := os.ReadFile("../../../../crates/am-lifecycle/src/tui_prompts.rs")
	if err != nil {
		t.Fatal(err)
	}
	if IsSwitchModelDialog(string(src)) {
		t.Error("the Rust source quoting the dialog is not a dialog")
	}
}

func TestQuotingTheDialogVerbatimLineByLineIsStillNotADialog(t *testing.T) {
	verbatim := "⏺ 這個框長這樣，三段字缺一不可：\n" +
		"  Switch model?\n" +
		"  1. Yes, switch to Haiku 4.5\n" +
		"  2. No, go back\n" +
		"  我已經在 pane_ready_for_prompt 補上判斷，關掉之後再送 prompt。\n" +
		"────────────────────\n" +
		"❯\n" +
		"────────────────────\n" +
		"  15m2dg | agents-manager | Opus 5 | 5h:96%\n"
	if IsSwitchModelDialog(verbatim) {
		t.Error("畫面上沒有真的框，只是回覆逐行引了原文")
	}
}

func TestComposerIsIdleOnlyWhenThePromptCursorStandsAlone(t *testing.T) {
	cases := []struct {
		lines []string
		want  bool
	}{
		{[]string{"❯"}, true},
		{[]string{"│ ❯ │"}, true},
		{[]string{"›"}, true},
		{[]string{"❯ 1. Yes, switch to Haiku 4.5"}, false},
		{[]string{"some other line"}, false},
		{[]string{}, false},
	}
	for _, c := range cases {
		if got := ComposerIsIdle(c.lines); got != c.want {
			t.Errorf("ComposerIsIdle(%q) = %v, want %v", c.lines, got, c.want)
		}
	}
}
