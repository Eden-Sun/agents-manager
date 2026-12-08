package composer

import (
	"fmt"
	"strings"
	"testing"
	"time"
)

func codexLongDraftScreen(msg []string, historyAbove bool) string {
	var rows []string
	if historyAbove {
		rows = append(rows, "› 上一則的問題", "• 上一則的回覆很長很長", "  續行的回覆", "")
	}
	for i, line := range msg {
		switch {
		case i == 0:
			rows = append(rows, "› "+line)
		case line == "":
			rows = append(rows, "")
		default:
			rows = append(rows, "  "+line)
		}
	}
	rows = append(rows, "", "gpt-6.1-sol · ~/project/agents-manager")
	return strings.Join(rows, "\n") + "\n"
}

func codexLongMessage() []string {
	m := []string{"請看以下比較表：", "", "| 項目 | 說明 | 狀態 |", "|---|---|---|"}
	for i := range 20 {
		m = append(m, fmt.Sprintf("| 第 %d 項 | 中文說明很長很長很長很長很長很長很長很長 | 完成 |", i))
	}
	return append(m, "", "    縮排的程式碼 fn main() {}", "", "最後一段，使用者自己打的。")
}

func TestCodexKnownMultilineWindowKeepsBlankRowsAndExcludesFooter(t *testing.T) {
	rows := make([]string, 48)
	for i := range rows {
		if i == 17 {
			rows[i] = ""
		} else {
			rows[i] = fmt.Sprintf("dispatch %d", i)
		}
	}
	screen := "› " + rows[0] + "\n"
	for _, row := range rows[1:] {
		screen += "  " + row + "\n"
	}
	screen += "\ngpt-6.1-sol context 13%\n"
	want := strings.Join(rows, "\n")
	if got, ok := ComposerTextWholeWithin("codex", screen, 72); !ok || got != want {
		t.Fatalf("tail 72: got %q ok=%v", got, ok)
	}
	if got, ok := ComposerTextWholeWithin("codex", screen, 24); !ok || got != want {
		t.Fatalf("tail 24: got %q ok=%v", got, ok)
	}
	if _, ok := ComposerTextWholeWithin("codex", strings.ReplaceAll(screen, "›", " "), 72); ok {
		t.Fatal("screen without the › marker must not read as a draft")
	}
}

func TestCodex43RowDraftIsReadBackExact(t *testing.T) {
	msg := codexLongMessage()
	screen := codexLongDraftScreen(msg, true)
	lines := Lines(screen)
	if ComposerTail("codex", lines) <= ComposerTailRows {
		t.Fatal("window must grow with the draft down to the footer")
	}
	if got, ok := ComposerTextWhole("codex", screen); !ok || got != strings.Join(msg, "\n") {
		t.Fatalf("draft not read back exactly: %q ok=%v", got, ok)
	}
	if st := BoxStateFor("codex", screen); st != BoxNonEmpty {
		t.Fatalf("box state = %v, want NonEmpty", st)
	}
}

func TestCodexHistoryPromptAboveAssistantOutputIsNotTheComposer(t *testing.T) {
	screen := "› 舊問題\n• 舊回覆\n  續行\n"
	if got, ok := ComposerTextWhole("codex", screen); ok {
		t.Fatalf("history prompt read as draft: %q", got)
	}
	if st := BoxStateFor("codex", screen); st != BoxUnready {
		t.Fatalf("box state = %v, want Unready", st)
	}
}

func TestClaudeContinuationLineStartingWithGlyphIsDraftText(t *testing.T) {
	screen := "────────\n❯ 請執行\n  ❯ npm test\n  第三段\n────────\n  host | pt | 5h:96%\n"
	if got, _ := ComposerTextWhole("claude", screen); got != "請執行\n❯ npm test\n第三段" {
		t.Fatalf("got %q", got)
	}
}

func TestClaudeDraftLineLookingLikeRuleIsDraftText(t *testing.T) {
	screen := "────────\n❯ 第一段\n  ---\n  第三段\n────────\n  host | pt | 5h:96%\n"
	if got, _ := ComposerTextWhole("claude", screen); got != "第一段\n---\n第三段" {
		t.Fatalf("got %q", got)
	}
}

func TestClaudeContinuationKeepsUsersOwnIndentation(t *testing.T) {
	screen := "────────\n❯ 第一段\n      縮排的程式\n────────\n  host | pt | 5h:96%\n"
	if got, _ := ComposerTextWhole("claude", screen); got != "第一段\n    縮排的程式" {
		t.Fatalf("got %q", got)
	}
}

func TestClaudeDraftEndingInClockTimeIsReadBackWhole(t *testing.T) {
	screen := "────────\n❯ call me at  10:30 PM\n────────\n  host | pt | 5h:96%\n"
	if got, _ := ComposerTextWhole("claude", screen); got != "call me at  10:30 PM" {
		t.Fatalf("got %q", got)
	}
}

const agyRule = "────────────────────────────────────────"

func agyReal(placeholder, footerRight string) string {
	return "      \x1b[38;5;75m▄▀▀▄\x1b[39m        Antigravity CLI 1.5.9\n\x1b[90m" + agyRule + "\x1b[39m\n\x1b[94m>\x1b[39m" + placeholder + "\n\x1b[90m" + agyRule + "\x1b[39m\n\x1b[90m? for shortcuts\x1b[39m    " + footerRight + "\n"
}

func agyRealHerdr(placeholder string) string {
	return "      Antigravity CLI 1.5.9\n\x1b[0m\x1b[38;5;8m" + agyRule + "\x1b[0m\n\x1b[0m\x1b[38;5;12m>\x1b[0m" + placeholder + "\n\x1b[0m\x1b[38;5;8m" + agyRule + "\x1b[0m\n\x1b[0m\x1b[38;5;8m? for shortcuts\x1b[0m\n"
}

func TestAgyRealModePlaceholdersAreEmptyOnStyledRead(t *testing.T) {
	for _, text := range []string{
		"Auto mode: edits & safe commands auto-approved (shift+tab to cycle)",
		"Accept-edits mode: file edits auto-approved (shift+tab to cycle)",
		"Plan mode: research & plan only (shift+tab to cycle)",
	} {
		sgr90 := agyReal(" \x1b[90m"+text+"\x1b[39m", "\x1b[32maccept-edits\x1b[39m · Gemini 3.8 Flash · high")
		if st := BoxStateFor("agy", sgr90); st != BoxEmpty {
			t.Fatalf("SGR 90 %q: box state %v, want Empty", text, st)
		}
		herdr := agyRealHerdr(" \x1b[38;5;8m" + text + "\x1b[0m")
		if st := BoxStateFor("agy", herdr); st != BoxEmpty {
			t.Fatalf("38;5;8 %q: box state %v, want Empty", text, st)
		}
	}
}

func TestAgyIdleScreenAndTypedPromptAreUnchanged(t *testing.T) {
	if st := BoxStateFor("agy", agyReal("", "Gemini 3.8 Flash · high")); st != BoxEmpty {
		t.Fatalf("idle: %v", st)
	}
	if st := BoxStateFor("agy", agyReal(" hello world", "Gemini 3.8 Flash · high")); st != BoxNonEmpty {
		t.Fatalf("typed: %v", st)
	}
	if st := BoxStateFor("agy", agyRealHerdr(" hello world")); st != BoxNonEmpty {
		t.Fatalf("typed herdr: %v", st)
	}
	if st := BoxStateFor("agy", agyReal(" x", "\x1b[32maccept-edits\x1b[39m · Gemini 3.8 Flash · high")); st != BoxNonEmpty {
		t.Fatalf("typed with footer: %v", st)
	}
}

func TestTypedTextNextToGrayTextStillCountsAndOtherKindsAreUnchanged(t *testing.T) {
	mixed := agyReal(" typed \x1b[90mgray\x1b[39m", "")
	if st := BoxStateFor("agy", mixed); st != BoxNonEmpty {
		t.Fatalf("mixed: %v", st)
	}
	claude := "\x1b[90m" + agyRule + "\x1b[39m\n❯ \x1b[90mAuto mode text\x1b[39m\n\x1b[90m" + agyRule + "\x1b[39m\n"
	if st := BoxStateFor("claude", claude); st != BoxNonEmpty {
		t.Fatalf("claude gray text must not be a hint: %v", st)
	}
}

func TestClaudeTypedTextContainingHintWordsIsNotAnEmptyBox(t *testing.T) {
	for _, text := range []string{"please try again", "看 /help", "retry later"} {
		screen := agyRule + "\n❯ " + text + "\n" + agyRule + "\n"
		if st := BoxStateFor("claude", screen); st != BoxNonEmpty {
			t.Fatalf("%q: %v", text, st)
		}
	}
}

func TestPlainWithoutHintsDropsAgyPlaceholderRowText(t *testing.T) {
	s := agyReal(" \x1b[90mAuto mode: edits & safe commands auto-approved (shift+tab to cycle)\x1b[39m", "")
	plain := PlainWithoutHints("agy", s)
	if strings.Contains(plain, "Auto mode") {
		t.Fatalf("placeholder kept: %q", plain)
	}
	if !strings.Contains(plain, ">") {
		t.Fatalf("glyph lost: %q", plain)
	}
}

func TestAgyStatusMessagesInFooterDoNotAffectBoxState(t *testing.T) {
	for _, msg := range []string{
		"Copied 3 lines (42 characters)",
		"Failed to save settings: permission denied",
		"Permission rules reloaded from settings.json",
	} {
		if st := BoxStateFor("agy", agyReal("", msg)); st != BoxEmpty {
			t.Fatalf("empty + %q: %v", msg, st)
		}
		if st := BoxStateFor("agy", agyReal(" user prompt", msg)); st != BoxNonEmpty {
			t.Fatalf("typed + %q: %v", msg, st)
		}
	}
}

func TestStepListAboveAgyComposerDoesNotChangeTheBox(t *testing.T) {
	steps := "  ✓ 1. Read the spec\n> 2. Run the tests\n  3. [ ] Update docs\n⋮ 1 more\nRunning command... 18s\n" +
		agyRule + "\n>\n" + agyRule + "\n? for shortcuts    Gemini 3.8 Flash · high\n"
	if st := BoxStateFor("agy", steps); st != BoxEmpty {
		t.Fatalf("empty box: %v", st)
	}
	if got, ok := ComposerText("agy", steps); ok {
		t.Fatalf("empty box read as draft: %q", got)
	}
	if !PaneAwaitsInput("agy", steps) {
		t.Fatal("empty agy box must await input")
	}
	typed := strings.Replace(steps, "\n>\n"+agyRule, "\n> 接著做\n"+agyRule, 1)
	if st := BoxStateFor("agy", typed); st != BoxNonEmpty {
		t.Fatalf("typed box: %v", st)
	}
	if got, _ := ComposerText("agy", typed); got != "接著做" {
		t.Fatalf("typed draft = %q", got)
	}
}

func TestCodexMainConversationCutsTheWorkspacePanel(t *testing.T) {
	var rows []string
	for i := range 12 {
		rows = append(rows, fmt.Sprintf("%-30s│ side %d", fmt.Sprintf("main %d", i), i))
	}
	rows[0] = fmt.Sprintf("%-30s│ workspace +", "main 0")
	screen := strings.Join(rows, "\n")
	got := CodexMainConversation(screen)
	if strings.Contains(got, "side") || strings.Contains(got, "workspace") {
		t.Fatalf("workspace panel not cut: %q", got)
	}
	if !strings.Contains(got, "main 3") {
		t.Fatalf("main conversation lost: %q", got)
	}
}

func TestCodexMainConversationLeavesPlainScreensAlone(t *testing.T) {
	screen := "› hi\n• ok\n"
	if got := CodexMainConversation(screen); got != screen {
		t.Fatalf("changed plain screen: %q", got)
	}
}

func TestStyledCellsReadsSGRAndDimAndRGB(t *testing.T) {
	cells := StyledCells("a\x1b[2mb\x1b[22m\x1b[38;2;1;2;3mc\x1b[39m\x1b[48;5;232md\r")
	if len(cells) != 4 {
		t.Fatalf("cells = %d, want 4 (\\r dropped)", len(cells))
	}
	if cells[0].Dim || !cells[1].Dim || cells[2].Dim {
		t.Fatal("dim flags wrong")
	}
	if cells[2].FgRGB == nil || *cells[2].FgRGB != (rgb{1, 2, 3}) {
		t.Fatalf("fg rgb = %v", cells[2].FgRGB)
	}
	if cells[3].BgRGB == nil || *cells[3].BgRGB != (rgb{8, 8, 8}) {
		t.Fatalf("bg rgb = %v", cells[3].BgRGB)
	}
}

func TestStripGrokDecorRemovesScrollbarAndClock(t *testing.T) {
	if got := StripGrokDecor("❯ draft text   10:30 PM █"); got != "❯ draft text" {
		t.Fatalf("got %q", got)
	}
	if got := StripGrokDecor("草稿 at 10:30 PM"); got != "草稿 at 10:30 PM" {
		t.Fatalf("no double space before clock must stay: %q", got)
	}
}

func TestPromptSuggestionReadsDimHintRows(t *testing.T) {
	screen := agyRule + "\n\x1b[38;5;8m❯\x1b[0m \x1b[2mrun the\x1b[0m\n\x1b[2mtests now\x1b[0m\n" + agyRule + "\n  host | pt\n"
	if got, ok := PromptSuggestion("claude", screen); !ok || got != "run the tests now" {
		t.Fatalf("suggestion = %q ok=%v", got, ok)
	}
	if _, ok := PromptSuggestion("codex", screen); ok {
		t.Fatal("suggestion is claude-only")
	}
}

func TestWarnDueRateLimitsPerPane(t *testing.T) {
	seen := map[string]time.Time{}
	now := time.Unix(1000, 0)
	if !WarnDue(seen, "p1", now) {
		t.Fatal("first warning must fire")
	}
	if WarnDue(seen, "p1", now.Add(599*time.Second)) {
		t.Fatal("same pane inside the window must stay quiet")
	}
	if !WarnDue(seen, "p2", now.Add(599*time.Second)) {
		t.Fatal("another pane must fire")
	}
	if !WarnDue(seen, "p1", now.Add(600*time.Second)) {
		t.Fatal("pane must fire again once the window has passed")
	}
}

func TestIsAgyPlaceholderMatchesModeLinesOnly(t *testing.T) {
	if !IsAgyPlaceholder("Plan mode: research only (shift+tab to cycle)") {
		t.Fatal("mode line not recognised")
	}
	if IsAgyPlaceholder("typed (shift+tab to cycle)") {
		t.Fatal("a typed line without mode: must not match")
	}
}
