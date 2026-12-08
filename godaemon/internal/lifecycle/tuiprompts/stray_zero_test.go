package tuiprompts

import (
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/composer"
)

const fixtureSurveyStray = "../../../../crates/am-lifecycle/src/lifecycle/fixtures/claude-2.1.332-survey-stray-zero.txt"

func TestTheRealNBSPZeroUnderA2132SurveyIsAStrayZero(t *testing.T) {
	stray := mustRustFixture(fixtureSurveyStray)
	if !strings.Contains(stray, "❯ 0\n") {
		t.Fatal("fixture must contain the NBSP zero row")
	}
	if !StrayZeroUnderSurvey(stray) {
		t.Error("NBSP zero under survey should be a stray zero")
	}
	if IsFeedbackSurvey(stray) {
		t.Error("輸入列有字時不是「可以按 0」的問卷")
	}
}

func TestAPlainSpaceZeroIsAStrayZeroAndTheEmptyComposerIsNot(t *testing.T) {
	stray := mustRustFixture(fixtureSurveyStray)
	if !StrayZeroUnderSurvey(strings.Replace(stray, "❯ 0", "❯ 0", 1)) {
		t.Error("plain-space zero should be a stray zero")
	}
	empty := strings.Replace(stray, "❯ 0", "❯ ", 1)
	if StrayZeroUnderSurvey(empty) {
		t.Error("empty composer is not a stray zero")
	}
	if !IsFeedbackSurvey(empty) {
		t.Error("清掉之後問卷仍認得，下一輪才能再按")
	}
}

func TestTextTheUserTypedIsNeverAStrayZero(t *testing.T) {
	stray := mustRustFixture(fixtureSurveyStray)
	for _, typed := range []string{"❯ 0abc", "❯ hi0", "❯ 00", "❯ 10", "❯ 0 0", "❯ abc"} {
		if StrayZeroUnderSurvey(strings.Replace(stray, "❯ 0", typed, 1)) {
			t.Errorf("%q should not be a stray zero", typed)
		}
	}
	multiline := strings.Replace(stray, "❯ 0\n", "❯ 0\n  second line\n", 1)
	if StrayZeroUnderSurvey(multiline) {
		t.Error("多行草稿第一行是 0 也不算")
	}
}

func TestAQuotedSurveyAboveAComposerHoldingZeroIsNotAStrayZero(t *testing.T) {
	screen := "⏺ How is Claude doing this session? (optional)\n  1: Bad    2: Fine   3: Good   0: Dismiss\n✻ Worked for 2s\n" +
		strings.Repeat("─", 40) + "\n❯ 0\n"
	if StrayZeroUnderSurvey(screen) {
		t.Error("quoted survey above a composer holding zero is not a stray zero")
	}
}

func TestASurveyOverAnEmptyComposerDoesNotBlockTyping(t *testing.T) {
	stray := mustRustFixture(fixtureSurveyStray)
	empty := strings.Replace(stray, "❯ 0", "❯ ", 1)
	if composer.BoxStateFor("claude", empty) != composer.BoxEmpty {
		t.Error("a survey over an empty composer should read Empty")
	}
	if composer.BoxStateFor("claude", stray) != composer.BoxNonEmpty {
		t.Error("a composer holding the stray zero should read NonEmpty")
	}
}

func TestTheRealNBSPSurveyComposerShapeStillRecognised(t *testing.T) {
	plain := mustRustFixture("../../../../crates/am-lifecycle/src/lifecycle/fixtures/claude-2.1.281-feedback-survey.txt")
	if !IsFeedbackSurvey(plain) {
		t.Fatal("plain 2.1.281 survey should be recognised")
	}
	nbsp := strings.Replace(plain, "\n❯\n", "\n❯ \n", 1)
	if nbsp == plain {
		t.Fatal("fixture must contain the empty composer row")
	}
	if !IsFeedbackSurvey(nbsp) {
		t.Error("空輸入列是 `❯`＋NBSP 時問卷也要認得出來")
	}
}

func TestAManualModeRowDoesNotHideTheEmptyComposerUnderASurvey(t *testing.T) {
	lines := splitLines(manualModeFinished2288)
	var row string
	for i := len(lines) - 1; i >= 0; i-- {
		if strings.TrimSpace(lines[i]) != "" {
			row = lines[i]
			break
		}
	}
	if !strings.Contains(row, "manual mode on") {
		t.Fatalf("row = %q", row)
	}
	if !sitsOnEmptyComposer([]string{row, "❯"}) {
		t.Error("mode row between survey and empty composer should not block")
	}
}

func TestComposerRegionFindsTheLastInputBoxOnly(t *testing.T) {
	rule := strings.Repeat("─", 40)
	screen := "old\n" + rule + "\n❯ a\n" + rule + "\nnote\n" + rule + "\n❯ typed\n  more\n" + rule + "\nstatus\n"
	lo, hi, ok := ComposerRegion(splitLines(screen))
	if !ok || lo != 6 || hi != 8 {
		t.Errorf("ComposerRegion = %d,%d,%v; want 6,8,true", lo, hi, ok)
	}
	menu := rule + "\n❯ 1. Yes\n  2. No\n" + rule + "\n"
	if _, _, ok := ComposerRegion(splitLines(menu)); ok {
		t.Error("選單列夾在兩條線之間也不是輸入框")
	}
	if _, _, ok := ComposerRegion([]string{"no rules", "❯ x"}); ok {
		t.Error("no rules means no composer region")
	}
}
