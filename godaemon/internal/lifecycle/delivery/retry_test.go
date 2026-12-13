package delivery

import (
	"fmt"
	"os"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/composer"
)

const rustFixtures = "../../../../crates/am-lifecycle/src/lifecycle/fixtures/"

func rustFixture(t *testing.T, name string) string {
	t.Helper()
	b, err := os.ReadFile(rustFixtures + name)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

const codexCompletionDraft = "這是隔離的測試，請只回覆測試字樣。\n第二行測試派工輸入框。\n第三行應完整保留 $AM_OUTBOX"
const codexCompletionDraftScreen = "› 這是隔離的測試，請只回覆測試字樣。\n  第二行測試派工輸入框。\n  第三行應完整保留 $AM_OUTBOX\n\n  GPT-6.2-Sol default · /tmp/am-codex-popup\n"

const retryRule = "─────────────────────────────────────────────"

func claudeScreen(transcript, boxRows []string) string {
	var b strings.Builder
	for _, l := range transcript {
		b.WriteString(l + "\n")
	}
	b.WriteString("✻ Crunching… (3s · esc to interrupt)\n")
	b.WriteString(retryRule + "\n")
	if len(boxRows) == 0 {
		b.WriteString("❯\n")
	} else {
		b.WriteString("❯ " + boxRows[0] + "\n")
		for _, r := range boxRows[1:] {
			b.WriteString("  " + r + "\n")
		}
	}
	b.WriteString(retryRule + "\n")
	b.WriteString("  user. | web | OP5 61% | 5h:53% | 7d:95%\n")
	return b.String()
}

func mayPress(kind, screen, text string, evidence, pressed bool) bool {
	return Services{}.mayPressRetrySubmit(kind, screen, text, evidence, pressed)
}

func codexPasteText() string {
	var b strings.Builder
	for i := 1; i <= 30; i++ {
		fmt.Fprintf(&b, "fixture line %d: 這是摺疊貼上的測試第 %d 行，用來確認 codex 會把長段貼上摺起來，不要送出\n", i, i)
	}
	return b.String()
}

func TestCodexCompletionFootersAboveTheCurrentComposerAreDetected(t *testing.T) {
	for _, popup := range []string{
		"no matches\n\n  \x1b[2menter insert · esc close\x1b[0m\n\n",
		"  Mentions\n  path\n  no matches\n\n  enter/tab insert · esc close · ↑/↓ select · ←/→ filter\n\n",
	} {
		eq(t, CodexCompletionOpen(popup+codexCompletionDraftScreen), true, "popup above the draft")
		history := popup + "› 引用選單的舊問題\n\n• 舊回覆\n\n" + codexCompletionDraftScreen
		eq(t, CodexCompletionOpen(history), false, "popup above an old prompt")
	}
	eq(t, CodexCompletionOpen(codexCompletionDraftScreen), false, "plain draft")
	quotedHint := "• 可用的快捷鍵如下\n\n  enter insert · esc close\n\n" + codexCompletionDraftScreen
	eq(t, CodexCompletionOpen(quotedHint), false, "quoted hint")
	matchingSkill := "› Create pet  [Skill] Create pets\n↓\n  enter insert · esc close\n\n" + codexCompletionDraftScreen
	eq(t, CodexCompletionOpen(matchingSkill), true, "matching skill")
	eq(t, CodexCompletionOpen("› /model  choose what model and reasoning effort to use\n› /mo\n  GPT-6.2-Sol default · /tmp/am-codex-popup\n"), true, "slash prefix")
	eq(t, CodexCompletionOpen("› /model  choose what model and reasoning effort to use\n  /fast  2x speed\n› /\n  GPT-6.2-Sol default · /tmp/am-codex-popup\n"), true, "bare slash")
	eq(t, CodexCompletionOpen("  /model  choose what model and reasoning effort to use\n› /這是一般訊息\n  第二行\n  GPT-6.2-Sol default · /tmp/am-codex-popup\n"), false, "prose after a slash")
}

func TestCodexEscapeRequiresBothAClosedMenuAndTheSameDraft(t *testing.T) {
	eq(t, CodexDraftReadyAfterEscape(codexCompletionDraftScreen, codexCompletionDraft), true, "closed menu, same draft")
	menu := "no matches\n\n  enter insert · esc close\n\n" + codexCompletionDraftScreen
	eq(t, mayPress("codex", menu, codexCompletionDraft, false, false), true, "menu over our draft may be retried")
	eq(t, CodexDraftReadyAfterEscape(menu, codexCompletionDraft), false, "menu still open")
	eq(t, CodexDraftReadyAfterEscape("›\n\n  GPT-6.2-Sol default · /tmp/am-codex-popup\n", codexCompletionDraft), false, "draft gone")
	edited := strings.ReplaceAll(codexCompletionDraftScreen, "$AM_OUTBOX", "$OTHER")
	eq(t, CodexDraftReadyAfterEscape(edited, codexCompletionDraft), false, "draft edited")
}

func TestCodexMultilineProseCanStartWithASlash(t *testing.T) {
	text := "/請回覆這段文字\n第二行"
	eq(t, strings.Join(SendPieces("codex", text), "|"), " "+text, "codex slash prose")
	eq(t, strings.Join(SendPieces("codex", "/help"), "|"), "/help", "one-line command")
	eq(t, strings.Join(SendPieces("claude", text), "|"), text, "claude unchanged")
}

func TestAgyLeadingQuestionMarkIsPastedAloneAndTheTextIsUnchanged(t *testing.T) {
	pieces := func(k, s string) string { return strings.Join(SendPieces(k, s), "|") }
	eq(t, pieces("agy", "?"), "\x1b[200~?\x1b[201~", "lone ?")
	eq(t, pieces("agy", "?abc\ndef"), "\x1b[200~?\x1b[201~|abc\ndef", "? then rest")
	eq(t, pieces("agy", "!ls"), "\x1b[200~!\x1b[201~|ls", "!")
	eq(t, pieces("agy", "@foo bar"), "\x1b[200~@\x1b[201~|foo bar", "@")
	eq(t, pieces("agy", "/help"), "/help", "slash untouched")
	eq(t, pieces("agy", "/ask ≤ 5"), "/|\x1b[200~ask ≤ 5\x1b[201~", "slash with non-ascii")
	eq(t, pieces("agy", "/line1\n≤480px"), "\x1b[200~/line1\n≤480px\x1b[201~", "multiline slash with non-ascii")
	eq(t, pieces("claude", "!ls"), "!ls", "claude !")
	eq(t, pieces("agy", "abc?"), "abc?", "? not leading")
	eq(t, pieces("agy", "narrow (≤480px)"), "\x1b[200~narrow (≤480px)\x1b[201~", "non-ascii bracketed")
	eq(t, pieces("claude", "?abc"), "?abc", "claude ?")
	eq(t, pieces("codex", "?"), "?", "codex ?")
	eq(t, strings.Join(SendPieces("claude", "?x"), ""), "?x", "joined")
}

func TestALongCodexDraftGetsExactlyOneRetryPressWhenTheFirstEnterDidNotTake(t *testing.T) {
	screen := rustFixture(t, "codex-synthetic-long-draft.txt")
	text := strings.TrimRight(rustFixture(t, "codex-synthetic-long-draft.expected.txt"), "\n")
	eq(t, mayPress("codex", screen, text, false, false), true, "first Enter did not take")
	eq(t, mayPress("codex", screen, text, false, true), false, "already pressed again")
	eq(t, mayPress("codex", screen, text, true, false), false, "evidence already grew")
}

func TestADigitLedClaudeMessageWaitsWhileTheFeedbackSurveyIsOpen(t *testing.T) {
	const survey = "⏺ How is Claude doing this session? (optional)\n  1: Bad    2: Fine   3: Good   0: Dismiss\n\n────────────────────\n❯\n────────────────────\n  user | desk | 5h:87%\n"
	eq(t, ClaudeSurveyTakesDigits("claude", "1. 先做", survey), true, "digit-led")
	eq(t, ClaudeSurveyTakesDigits("claude", "2", survey), true, "lone digit")
	eq(t, ClaudeSurveyTakesDigits("claude", "先做 1. 再說", survey), false, "not digit-led")
	eq(t, ClaudeSurveyTakesDigits("claude", "1. 先做", "❯ \n────\n"), false, "no survey")
	eq(t, ClaudeSurveyTakesDigits("codex", "1. 先做", survey), false, "claude only")
}

func TestAHistoryPromptOrATruncatedOrMenuFrameNeverGetsARetryPress(t *testing.T) {
	long := rustFixture(t, "codex-synthetic-long-draft.txt")
	text := strings.TrimRight(rustFixture(t, "codex-synthetic-long-draft.expected.txt"), "\n")
	eq(t, mayPress("codex", "› 舊問題\n• 舊回覆\n", "舊問題", false, false), false, "history prompt")
	truncated := strings.Join(rustLines(long)[:12], "\n")
	eq(t, mayPress("codex", truncated, text, false, false), false, "truncated")
	eq(t, mayPress("codex", rustFixture(t, "codex-0.169.1-hooks-review.txt"), text, false, false), false, "menu")
}

func TestMacosLocalANumberedChoiceIsNotAComposerDraft(t *testing.T) {
	r := Recognizers{}
	menu := "Choose an option\n❯ 1. Example first\n  2. Example second\n"
	eq(t, r.BoxState("claude", menu), composer.BoxUnready, "menu")
	eq(t, r.BoxStateWithin("claude", menu, 24), composer.BoxUnready, "menu within")
	ansi := "Choose an option\n\x1b[35m❯ 1. Example first\x1b[0m\n  2. Example second\n"
	eq(t, r.BoxState("claude", ansi), composer.BoxUnready, "ansi menu")
	eq(t, Recognizers{AgyBlockingDialog: func(string) bool { return false }}.BoxState("agy", menu), composer.BoxStateFor("agy", menu), "agy falls through")
}

func TestMacosLocalANumberedDraftOrAnOldMenuAboveAComposerIsNotAnOpenChoice(t *testing.T) {
	r := Recognizers{}
	draft := "────────────\n❯ 1. First item\n  2. Second item\n────────────\n"
	eq(t, ClaudeOpenChoiceMenu(draft), false, "numbered draft")
	eq(t, r.BoxState("claude", draft), composer.BoxNonEmpty, "draft")
	quoted := "Earlier answer\n❯ 1. First option\n  2. Second option\n────────────\n❯\n────────────\n"
	eq(t, ClaudeOpenChoiceMenu(quoted), false, "old menu")
	eq(t, r.BoxState("claude", quoted), composer.BoxEmpty, "empty box under it")
}

func TestAProofWeCannotReadNeverEarnsASecondPaste(t *testing.T) {
	for _, c := range [][2]bool{{true, false}, {true, true}, {false, false}, {false, true}} {
		eq(t, ShouldRepaste(Proof{Kind: ProofUnverified}, c[0], c[1]), false, fmt.Sprintf("unverified %v %v", c[0], c[1]))
	}
	readable := Proof{Kind: ProofEchoRow}
	eq(t, ShouldRepaste(readable, true, false), true, "empty box, no evidence")
	eq(t, ShouldRepaste(readable, true, true), false, "evidence grew")
	eq(t, ShouldRepaste(readable, false, false), false, "box has text")
}

func TestReplacingTheComposerAfterTheFirstEnterNeverSendsASecondEnter(t *testing.T) {
	before := claudeScreen(nil, []string{"A"})
	got, ok := composer.ComposerTextWhole("claude", before)
	eq(t, ok && got == "A", true, "before the first Enter")
	after := claudeScreen(nil, []string{"B"})
	enters := 1
	if mayPress("claude", after, "A", false, false) {
		enters++
	}
	eq(t, enters, 1, "B was not part of this delivery")
}

func TestAClaudeFoldStillCountsByItsLineCount(t *testing.T) {
	folded := claudeScreen(nil, []string{"[Pasted text #1 +2 lines]"})
	eq(t, ComposerStillHolds("claude", folded, "a\nb\nc"), true, "line count matches")
	eq(t, ComposerStillHolds("claude", folded, "a\nb\nc\nd"), false, "line count differs")
}

func TestRetrySubmitRequiresTheWholeOriginalDraftAndNoPositiveEvidence(t *testing.T) {
	original := claudeScreen(nil, []string{"first", "last"})
	eq(t, mayPress("claude", original, "first\nlast", false, false), true, "original")
	eq(t, mayPress("claude", original, "first\nlast", true, false), false, "evidence")
	eq(t, mayPress("claude", original, "first\nlast", false, true), false, "pressed")
	changed := claudeScreen(nil, []string{"changed", "last"})
	eq(t, mayPress("claude", changed, "first\nlast", false, false), false, "changed")
	eq(t, mayPress("claude", "unreadable", "first\nlast", false, false), false, "unreadable")
}

func TestADraftTheTUIWrappedAcrossRowsStillGetsItsRetryEnter(t *testing.T) {
	text := "alpha beta gamma delta epsilon"
	eq(t, mayPress("claude", claudeScreen(nil, []string{"alpha beta", "gamma delta epsilon"}), text, false, false), true, "wrapped")
	eq(t, mayPress("claude", claudeScreen(nil, []string{"alpha beta", "gamma delta other"}), text, false, false), false, "tail replaced")
}

func TestACJKDraftTheTUIWrappedWithoutSpacesStillGetsItsRetryEnter(t *testing.T) {
	text := "這是一則很長的中文草稿沒有空白所以會折行"
	eq(t, mayPress("claude", claudeScreen(nil, []string{"這是一則很長的中文草稿", "沒有空白所以會折行"}), text, false, false), true, "wrapped")
	eq(t, mayPress("claude", claudeScreen(nil, []string{"這是一則很長的中文草稿", "沒有空白所以換掉了"}), text, false, false), false, "tail replaced")
}

func TestIssue1666AWhitespaceOnlyEditInsideARowNeverEarnsARetryEnter(t *testing.T) {
	for _, c := range [][2]string{
		{"send to ann a", "send to anna"},
		{"send to anna", "send to ann a"},
		{"處理 a b", "處理 ab"},
		{"處理 ab", "處理 a b"},
		{"alpha beta", "alpha  beta"},
		{"alpha  beta", "alpha beta"},
	} {
		text, shown := c[0], c[1]
		eq(t, mayPress("claude", claudeScreen(nil, []string{shown}), text, false, false), false, fmt.Sprintf("%q edited to %q", text, shown))
		eq(t, mayPress("claude", claudeScreen(nil, []string{text}), text, false, false), true, fmt.Sprintf("%q untouched", text))
	}
}

func TestIssue1666OnlyTheSeamsBetweenRowsMayStandForAMissingWrap(t *testing.T) {
	multi := "第一行\n    縮排的程式\n\n結尾"
	press := func(rows []string, text string) bool {
		return mayPress("claude", claudeScreen(nil, rows), text, false, false)
	}
	eq(t, press([]string{"第一行", "    縮排的程式", "", "結尾"}, multi), true, "same")
	eq(t, press([]string{"第一行", "    縮排的程式", "結尾"}, multi), false, "blank removed")
	eq(t, press([]string{"第一行", "", "    縮排的程式", "", "結尾"}, multi), false, "blank added")
	eq(t, press([]string{"第一行", "", "結尾"}, "第一行\n結尾"), false, "extra blank row")
	eq(t, press([]string{"abcdefghij", "klmnop"}, "abcdefghijklmnop"), true, "hard wrap")
	eq(t, press([]string{"abcde", "fghij"}, "abcde fghij"), true, "soft wrap")
	eq(t, press([]string{"abcde", "fghij"}, "abcde\nfghij"), true, "real newline")
	eq(t, press([]string{"abcde", " fghij"}, "abcdefghij"), false, "indent added at the seam")
	eq(t, press([]string{"abcde", "fghij", "k"}, "abcde fghij"), false, "trailing text")
	eq(t, press([]string{"abcde"}, "abcde fghij"), false, "short")
}

func TestCodexLongMultilineDraftKeepsBlankRowsForTheBoundedSubmitRetry(t *testing.T) {
	rows := make([]string, 48)
	for i := range rows {
		if i != 17 {
			rows[i] = fmt.Sprintf("dispatch step %d: preserve exact text", i)
		}
	}
	text := strings.Join(rows, "\n")
	var b strings.Builder
	b.WriteString(strings.Repeat("old output\n", 340))
	b.WriteString("\x1b[36m›\x1b[0m " + rows[0] + "\n")
	for _, r := range rows[1:] {
		b.WriteString("  " + r + "\n")
	}
	b.WriteString("\ngpt-6.1-sol · context 13%\n")
	screen := b.String()
	eq(t, mayPress("codex", screen, text, false, false), true, "retry")
	eq(t, mayPress("codex", screen, text, false, true), false, "pressed")
	eq(t, mayPress("codex", screen, text, true, false), false, "evidence")
	eq(t, mayPress("codex", strings.ReplaceAll(screen, "dispatch step 47:", "modified step 47:"), text, false, false), false, "changed")
	eq(t, mayPress("codex", strings.ReplaceAll(screen, "›", " "), text, false, false), false, "no composer")
}

func TestACodexFoldOfOurTextStillCountsAsInTheComposer(t *testing.T) {
	screen := fixture(t, "codex_folded_paste_screen.txt")
	eq(t, ComposerStillHolds("codex", screen, codexPasteText()), true, "character count")
	eq(t, ComposerStillHolds("codex", strings.ReplaceAll(screen, "1752", "3552"), codexPasteText()), false, "byte count is not codex's number")
	eq(t, ComposerStillHolds("codex", strings.ReplaceAll(screen, "1752", "999"), codexPasteText()), false, "someone else's fold")
}

func TestACodexFoldOfOurTextCountsAsStillInTheBoxForTheLateProofToo(t *testing.T) {
	screen := fixture(t, "codex_folded_paste_screen.txt")
	eq(t, TextStillInBox("codex", screen, codexPasteText()), true, "ours")
	eq(t, TextStillInBox("codex", strings.ReplaceAll(screen, "1752", "999"), codexPasteText()), false, "someone else's fold")
}

func TestACodexFoldThatStaysAfterTheEnterGetsExactlyOneMore(t *testing.T) {
	screen := fixture(t, "codex_folded_paste_screen.txt")
	text := codexPasteText()
	pressed, presses := false, 0
	for range SubmitChecks {
		if mayPress("codex", screen, text, false, pressed) {
			presses++
			pressed = true
		}
	}
	eq(t, presses, 1, "the label stays, still one press")
}
