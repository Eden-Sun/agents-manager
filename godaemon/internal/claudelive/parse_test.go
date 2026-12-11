package claudelive

import (
	"os"
	"path/filepath"
	"testing"
)

const screen = "❯ /model sonnet\n" +
	"  ⎿  Set model to Sonnet 5.5 and saved as your default for new sessions\n" +
	"\n" +
	"❯ /effort high\n" +
	"  ⎿  Set effort level to high (saved as your default for new sessions): Comprehensive implementation with extensive\n" +
	"     testing and documentation\n"

const auto = "❯ /effort auto\n  ⎿  Effort level set to auto\n"

func p(s string) *string { return &s }

func same(a, b *string) bool { return a == nil && b == nil || a != nil && b != nil && *a == *b }

func expect(t *testing.T, got Switch, model, effort *string, msg string) {
	t.Helper()
	if !same(got.Model, model) || !same(got.Effort, effort) {
		show := func(s *string) string {
			if s == nil {
				return "<nil>"
			}
			return *s
		}
		t.Fatalf("%s: got model=%s effort=%s, want model=%s effort=%s", msg, show(got.Model), show(got.Effort), show(model), show(effort))
	}
}

func TestReadsTheLastModelAndEffortSwitch(t *testing.T) {
	expect(t, Parse(screen), p("claude-sonnet-5-5"), p("high"), "both")
	later := screen + "\n❯ /model opus\n  ⎿  Set model to Opus 5.5 (default)\n"
	expect(t, Parse(later), p("claude-opus-5-5"), p("high"), "取最後一次")
}

func TestIgnoresTheSameWordsOutsideASlashCommandOutput(t *testing.T) {
	quoted := "⏺ 我會執行 /model，畫面會顯示 Set model to Sonnet 5.5\n  Set effort level to max\n"
	expect(t, Parse(quoted), nil, nil, "quoted")
	expect(t, Parse("❯ /model x\n  ⎿  Set model to Something Weird\n"), nil, nil, "認不出的顯示名不猜")
}

func TestIgnoresToolOutputThatLooksLikeModelOrEffortConfirmation(t *testing.T) {
	tool := "⏺ Bash(cat source.rs)\n  ⎿ Set model to Sonnet 5.5 and saved as your default for new sessions\n" +
		"⏺ Bash(cat tests.rs)\n  ⎿ Set effort level to high (saved as your default for new sessions): output\n"
	expect(t, Parse(tool), nil, nil, "tool output")
}

func TestARealSlashCommandAfterToolOutputIsStillRecognised(t *testing.T) {
	s := "⏺ Bash(cat tests.rs)\n  ⎿ Set model to Opus 5.5 and saved as your default\n\n❯ /model sonnet\n  ⎿  Set model to Sonnet 5.5 and saved as your default for new sessions\n\n⏺ Bash(cat tests.rs)\n  ⎿ Set effort level to max: spoof\n"
	expect(t, Parse(s), p("claude-sonnet-5-5"), nil, "real")
	spoof := "⏺ Bash(cat log)\n    ❯ /model sonnet\n  ⎿ Set model to Sonnet 5.5 and saved\n❯ /model sonnet\n\n⏺ Bash(x)\n  ⎿ Set model to Opus 5.5\n"
	expect(t, Parse(spoof), nil, nil, "spoof")
}

func TestEffortAutoIsRecordedAsTheCLIDefaultAndSupersedesAnEarlierLevel(t *testing.T) {
	expect(t, Parse(auto), nil, p("default"), "auto")
	expect(t, Parse("❯ /effort auto\n  ⎿  Effort level set to auto (this session only)\n"), nil, p("default"), "session only")
	expect(t, Parse(screen+"\n"+auto), p("claude-sonnet-5-5"), p("default"), "high 之後 auto：取最後一次")
	back := auto + "\n❯ /effort low\n  ⎿  Set effort level to low (this session only): x\n"
	expect(t, Parse(back), nil, p("low"), "auto 之後再選等級：取最後一次")
}

func TestEffortAutoNeedsTheExactSentenceInARealSlashOutput(t *testing.T) {
	for _, line := range []string{
		"Effort set to auto for this session, but CLAUDE_CODE_EFFORT_LEVEL=high still controls this session",
		"Cleared effort from settings, but CLAUDE_CODE_EFFORT_LEVEL=high still controls this session",
		"Not applied: CLAUDE_CODE_EFFORT_LEVEL=high overrides effort this session, and auto is session-only (nothing saved)",
		"Effort level set to auto · Ultracode off",
		"Effort level set to automatic",
	} {
		expect(t, Parse("❯ /effort auto\n  ⎿  "+line+"\n"), nil, nil, line)
	}
	expect(t, Parse("⏺ Bash(cat log)\n  ⎿ Effort level set to auto\n"), nil, nil, "工具輸出裡的同一句不算")
}

func TestADotMarkerRowClearsThePendingSlashCommandLikeTheRecordMarker(t *testing.T) {
	expect(t, Parse("❯ /model sonnet\n● Ran a command\n  ⎿  Set model to Opus 5.5\n"), nil, nil, "dot marker")
}

func TestOneConfirmationLinePerCommand(t *testing.T) {
	s := "❯ /model sonnet\n  ⎿  Set model to Sonnet 5.5\n  ⎿  Set model to Opus 5.5\n"
	expect(t, Parse(s), p("claude-sonnet-5-5"), nil, "第二行 ⎿ 已沒有指令可配")
	expect(t, Parse("❯ /help\n  ⎿  Set model to Opus 5.5\n"), nil, nil, "別的指令")
	expect(t, Parse("❯ /models\n  ⎿  Set model to Opus 5.5\n"), nil, nil, "指令要整個字相同")
	expect(t, Parse("❯/model\n  ⎿  Set model to Opus 5.5\n"), p("claude-opus-5-5"), nil, "❯ 後直接接指令")
	expect(t, Parse("❯ /model sonnet\n\n  ⎿  Set model to Opus 5.5\n"), p("claude-opus-5-5"), nil, "空行不清")
	expect(t, Parse("❯ /model sonnet\nsome text\n  ⎿  Set model to Opus 5.5\n"), p("claude-opus-5-5"), nil, "非 ⏺／● 的行不清")
	for _, indent := range []string{"", "\t", "      "} {
		expect(t, Parse("❯ /model sonnet\n"+indent+"⎿  Set model to Opus 5.5\n"), p("claude-opus-5-5"), nil, "任意縮排的 ⎿："+indent)
	}
	expect(t, Parse("❯ /model sonnet\n  quoted ⏺ marker\n  ⎿  Set model to Opus 5.5\n"), p("claude-opus-5-5"), nil, "⏺ 要在行首才清")
}

func TestDisplayNamesMapToModelIDs(t *testing.T) {
	for name, want := range map[string]*string{
		"Sonnet 5.5":                     p("claude-sonnet-5-5"),
		"OPUS 5.5":                       p("claude-opus-5-5"),
		"Haiku 5.5 and saved as default": p("claude-haiku-5-5"),
		"Fable 5.2 (with 1M context)":    p("claude-fable-5-2"),
		"Opus 5":                         p("claude-opus-5"),
		"Opus 5.5[1m]":                   nil,
		"Opus five":                      nil,
		"Opus":                           nil,
		"Gemini 3":                       nil,
		"HAIKU 5.5":                      nil,
		"  Sonnet   5.5  ":               p("claude-sonnet-5-5"),
	} {
		expect(t, Parse("❯ /model x\n  ⎿  Set model to "+name+"\n"), want, nil, name)
	}
}

func TestEffortLevelsTakeTheLeadingLetters(t *testing.T) {
	for level, want := range map[string]*string{
		"high":            p("high"),
		"XHigh (session)": p("xhigh"),
		"max: Maximum":    p("max"),
		"9high":           nil,
		"":                nil,
		"hé x":            p("h"),
	} {
		expect(t, Parse("❯ /effort x\n  ⎿  Set effort level to "+level+"\n"), nil, want, level)
	}
}

func TestCRLFScreensReadTheSame(t *testing.T) {
	crlf := "❯ /effort auto\r\n  ⎿  Effort level set to auto\r\n"
	expect(t, Parse(crlf), nil, p("default"), "crlf")
}

func TestRealClaudeScreensWithoutASwitchParseToNothing(t *testing.T) {
	const root = "../../../web/src/lib/__fixtures__/"
	names := []string{
		"claude-2.1.281-multiselect-typed.txt", "claude-2.1.281-session-paused.txt", "claude-askq-preview-213x55.txt",
		"claude-repo-multiselect-1887.txt", "fabrik-multiselect.txt", "fabrik-review.txt", "fullscreen-offer.txt",
		"opu-radio.txt", "type-something-idle.txt", "type-something-review.txt", "type-something-typed.txt",
	}
	for _, n := range names {
		raw, err := os.ReadFile(filepath.Join(root, n))
		if err != nil {
			t.Fatal(err)
		}
		if got := Parse(string(raw)); !got.IsZero() {
			t.Fatalf("%s: %+v", n, got)
		}
	}
}

func TestARealEffortSwitchScreenIsRead(t *testing.T) {
	raw, err := os.ReadFile("../lifecycle/poller/testdata/effort_max_lost.txt")
	if err != nil {
		t.Fatal(err)
	}
	expect(t, Parse(string(raw)), nil, p("max"), "effort_max_lost")
}
