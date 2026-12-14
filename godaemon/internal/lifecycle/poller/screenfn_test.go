package poller

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/composer"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/screen"
)

func fx(t *testing.T, name string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func some(t *testing.T, s string, ok bool, want string, what string) {
	t.Helper()
	if !ok || s != want {
		t.Fatalf("%s: got (%q, %v), want %q", what, s, ok, want)
	}
}

func none(t *testing.T, s string, ok bool, what string) {
	t.Helper()
	if ok {
		t.Fatalf("%s: got %q, want none", what, s)
	}
}

func screenReply(kind, text string, sent ...string) (string, bool) {
	return ScreenReply(nil, kind, text, sent)
}

func TestGrokWelcome120colIsNotAReply(t *testing.T) {
	s, ok := screenReply("grok", fx(t, "grok-1.0.70-welcome-120col.txt"))
	none(t, s, ok, "welcome")
}

func TestGrokWelcomeChromeDoesNotSwallowAFollowingAnswer(t *testing.T) {
	answer := "切到 main 分支。\n按 ctrl+u 清除。"
	s, ok := screenReply("grok", fx(t, "grok-1.0.70-welcome-120col.txt")+"\n"+answer+"\n")
	some(t, s, ok, answer, "answer")
}

func TestGrokWelcomeWordsInNormalAnswersAreKept(t *testing.T) {
	answer := "切到 main 分支。\n按 ctrl+u 清除。\nmain ~/project/agents-manager\nmain starts the server.\nComing from Claude Code? 這是使用說明。\nUse ctrl+u to clear input."
	s, ok := screenReply("grok", answer)
	some(t, s, ok, answer, "answer")
}

func TestLiveAlertSurfacesCodexLimitHit(t *testing.T) {
	s, ok := LiveAlert("codex", fx(t, "codex_limit_hit.txt"))
	if !ok || !strings.Contains(strings.ToLower(s), "hit your usage limit") {
		t.Fatalf("got %q %v", s, ok)
	}
}

func TestLiveAlertCatchesARetryBanner(t *testing.T) {
	screen := "❯ do the thing\n● Running 3 shell commands…\n  ⎿ $ ls\n✻ API error · Retrying in 0s · attempt 1/10"
	s, ok := LiveAlert("claude", screen)
	some(t, s, ok, "API error · Retrying in 0s · attempt 1/10", "claude")
	s, ok = LiveAlert("codex", "stream error: 503 upstream; retrying 2/5 in 1s")
	some(t, s, ok, "stream error: 503 upstream; retrying 2/5 in 1s", "codex")
	two := "API error · Retrying in 0s · attempt 1/10\nAPI error · Retrying in 4s · attempt 2/10"
	s, ok = LiveAlert("claude", two)
	if !ok || !strings.HasSuffix(s, "attempt 2/10") {
		t.Fatalf("two: %q", s)
	}
}

func TestLiveAlertReads2_1_337RetrySpinnerRow(t *testing.T) {
	for name, file := range map[string]string{
		"429 rate":  "claude-2.1.337-retry-429-rate.txt",
		"429 usage": "claude-2.1.337-retry-429-usage-limit.txt",
		"529":       "claude-2.1.337-retry-529.txt",
		"500":       "claude-2.1.337-retry-500.txt",
	} {
		s, ok := LiveAlert("claude", fx(t, file))
		if !ok || !strings.Contains(s, "retrying in") || !strings.Contains(s, "attempt") {
			t.Fatalf("%s: %q %v", name, s, ok)
		}
	}
}

func TestTheRetryAlertClearsOnceTheRequestRecovers(t *testing.T) {
	s, ok := LiveAlert("claude", fx(t, "claude-2.1.337-retry-recovered.txt"))
	none(t, s, ok, "recovered")
}

func TestAQuotedRetryRowIsNotAnAlert(t *testing.T) {
	reply := "❯ 看一下 log\n⏺ 日誌裡有這行：\n  ✻ 529 Overloaded · retrying in 6s · attempt 5/10\n\n❯ \n"
	s, ok := LiveAlert("claude", reply)
	none(t, s, ok, "reply")
	tool := "❯ 看一下 log\n● Running (cat log)\n  ⎿  ✻ 529 Overloaded · retrying in 6s · attempt 5/10\n"
	s, ok = LiveAlert("claude", tool)
	none(t, s, ok, "tool")
}

func TestLiveAlertIgnoresIdentifiersThatContainRetryAndError(t *testing.T) {
	screen := "⏺ Bash(cat > tests/test_ctbc.py <<'EOF'\n      def test_otp_rejected_on_retry_still_propagates_stage_error():\n      EOF)\n"
	s, ok := LiveAlert("claude", screen)
	none(t, s, ok, "identifier")
	s, ok = LiveAlert("claude", "✻ API error · Retrying in 3s · attempt 1/10\n")
	some(t, s, ok, "API error · Retrying in 3s · attempt 1/10", "real")
}

func TestLiveAlertIgnoresTheAgentTalkingAboutErrors(t *testing.T) {
	for _, no := range []string{
		"I fixed the error in the parser.",
		"Retrying the test suite now",
		"The " + strings.Repeat("x", 300) + " error means we should retry the request later on.",
		`62|note||{"action":"protocol_error","attempt":3,"bot":"t1-dev-2","error":"report.status 必須是 done 或 blocked"}|06:12`,
		`{"error":"timeout","retry":true}`,
		"API error handling 已補上，之後再看",
	} {
		if _, ok := LiveAlert("claude", no); ok {
			t.Fatalf("%q alerted: %q", no, no)
		}
	}
	if _, ok := LiveAlert("claude", "API error · Retrying in 2s · attempt 2/10"); !ok {
		t.Fatal("real banner missed")
	}
}

func TestLiveAlertIgnoresCodeAndToolOutputThatSaysErrorAndRetrying(t *testing.T) {
	code := `Err(e) => tracing::warn!(error = ?e, "herdr update: cannot read bot states; retrying"),`
	screen := "❯ 看一下 herdr_upgrade\n⏺ Bash(sed -n '1,80p' daemon/src/herdr_upgrade.rs)\n  ⎿  " + code + "\n✻ Thinking…\n"
	for _, c := range [][2]string{
		{"claude", screen},
		{"claude", "      " + code},
		{"claude", "  ⎿  API error · Retrying in 3s · attempt 1/10"},
		{"codex", "• " + code},
	} {
		if s, ok := LiveAlert(c[0], c[1]); ok {
			t.Fatalf("%q alerted: %q", c[1], s)
		}
	}
	if _, ok := LiveAlert("claude", "✻ API error · Retrying in 3s · attempt 1/10"); !ok {
		t.Fatal("claude banner missed")
	}
	if _, ok := LiveAlert("codex", "stream error: 503 upstream; retrying 2/5 in 1s"); !ok {
		t.Fatal("codex banner missed")
	}
}

func TestAClippedAttachmentEchoIsNotAnAnswer(t *testing.T) {
	echo := fx(t, "grok_attachment_echo.txt")
	cleaned, ok := screen.CleanScreen("grok", echo)
	some(t, cleaned, ok, "附加圖片（請讀取這個檔案來查看）： …", "clean")
	s, ok := screenReply("grok", echo, fx(t, "sent_with_attachment.txt"))
	none(t, s, ok, "reply")
}

func TestTheTypedLineAloneDoesNotCoverTheEcho(t *testing.T) {
	_, ok := screenReply("grok", fx(t, "grok_attachment_echo.txt"), "是否能有更好的ui表示法")
	if !ok {
		t.Fatal("typed line alone covered the clipped echo")
	}
}

func TestAReplyAfterAClippedEchoSurvives(t *testing.T) {
	screen := strings.Replace(fx(t, "grok_attachment_echo.txt"),
		"附加圖片（請讀取這個檔案來查看）： …",
		"附加圖片（請讀取這個檔案來查看）： …\n\n     好的，我看過圖了。", 1)
	s, ok := screenReply("grok", screen, fx(t, "sent_with_attachment.txt"))
	some(t, s, ok, "好的，我看過圖了。", "reply")
}

func TestAReplyThatMerelyEndsInAnEllipsisIsKept(t *testing.T) {
	text := "不太確定，讓我先看看那個檔案…"
	if got := StripEchoedPrompt(text, fx(t, "sent_with_attachment.txt")); got != text {
		t.Fatalf("got %q", got)
	}
}

func TestAShortClippedLineIsNotTreatedAsAnEcho(t *testing.T) {
	if IsClippedEcho("附加…", []string{"附加圖片（請讀取這個檔案來查看）："}) {
		t.Fatal("short clipped line is an echo")
	}
	if !IsClippedEcho("附加圖片（請讀取這個檔案來查看）： …", []string{"附加圖片（請讀取這個檔案來查看）：", "/tmp/a.png"}) {
		t.Fatal("clipped echo missed")
	}
}

const unsentImageRows = "❯ [Image #6]試著對claude max方案增加 fable用量的讀取\n  附加圖片（請讀取這個檔案來查看）："

func TestAnUnsentPromptIsSeenInTheComposer(t *testing.T) {
	screen := fx(t, "claude_unsent_prompt.txt")
	got, ok := composer.ComposerText("claude", screen)
	some(t, got, ok, "[Image #6]試著對claude max方案增加 fable用量的讀取\n附加圖片（請讀取這個檔案來查看）：", "composer")
	if !ComposerHoldsPrompt("claude", screen, fx(t, "sent_unsent_prompt.txt")) {
		t.Fatal("not held")
	}
}

func TestANoBreakSpaceAfterTheMarkerStillReadsAsTheComposerHoldsPrompt(t *testing.T) {
	screen := strings.Replace(fx(t, "claude_unsent_prompt.txt"), "❯ [Image #6]", "❯ [Image #6]", 1)
	if _, ok := composer.ComposerText("claude", screen); !ok {
		t.Fatal("composer unreadable")
	}
	if !ComposerHoldsPrompt("claude", screen, fx(t, "sent_unsent_prompt.txt")) {
		t.Fatal("not held")
	}
	if composer.PaneAwaitsInput("claude", screen) {
		t.Fatal("awaits input")
	}
}

func TestAnAcceptedPromptLeavesTheComposerEmpty(t *testing.T) {
	screen := strings.Replace(fx(t, "claude_unsent_prompt.txt"), unsentImageRows, "❯", 1)
	if got, ok := composer.ComposerText("claude", screen); ok {
		t.Fatalf("composer %q", got)
	}
	if ComposerHoldsPrompt("claude", screen, fx(t, "sent_unsent_prompt.txt")) {
		t.Fatal("held")
	}
}

func TestOtherTextInTheComposerIsNotOurPrompt(t *testing.T) {
	if ComposerHoldsPrompt("claude", fx(t, "claude_unsent_prompt.txt"), "完全不一樣的另一個問題") {
		t.Fatal("held")
	}
	if got, ok := composer.ComposerText("grok", fx(t, "grok_screen.txt")); ok {
		t.Fatalf("grok composer %q", got)
	}
}

func TestAFoldedPasteWhoseLineCountMatchesIsOurPrompt(t *testing.T) {
	sent := "[daemon 自動通知]子 agent v4 停在 blocked\n\n原文：\n```text\nDo you want to proceed?\n```\n要回它就用 herdr agent prompt"
	if strings.Count(sent, "\n") != 6 {
		t.Fatal("fixture")
	}
	folded := strings.Replace(fx(t, "claude_unsent_prompt.txt"), unsentImageRows, "❯ [Pasted text #3 +6 lines]", 1)
	if !ComposerHoldsPrompt("claude", folded, sent) {
		t.Fatal("fold of ours not held")
	}
	if ComposerHoldsPrompt("claude", folded, "第一行\n第二行") {
		t.Fatal("other line count held")
	}
	typing := strings.Replace(folded, "+6 lines]", "+6 lines] 再補一句", 1)
	if ComposerHoldsPrompt("claude", typing, sent) {
		t.Fatal("typed beside the fold held")
	}
	if ComposerHoldsPrompt("codex", folded, sent) {
		t.Fatal("claude fold held in codex")
	}
}

func TestADraftWhoseTailWasEditedIsNotOurPrompt(t *testing.T) {
	sent := "請幫我整理這週的會議紀錄並列出每個人的待辦事項"
	edited := "請幫我整理這週的會議紀錄並把每個人的待辦改成表格"
	if string([]rune(sent)[:12]) != string([]rune(edited)[:12]) {
		t.Fatal("fixture heads differ")
	}
	screen := strings.Replace(fx(t, "claude_unsent_prompt.txt"), unsentImageRows, "❯ "+edited, 1)
	got, ok := composer.ComposerText("claude", screen)
	some(t, got, ok, edited, "composer")
	if ComposerHoldsPrompt("claude", screen, sent) {
		t.Fatal("edited draft held")
	}
	intact := strings.Replace(fx(t, "claude_unsent_prompt.txt"), unsentImageRows, "❯ "+sent, 1)
	if !ComposerHoldsPrompt("claude", intact, sent) {
		t.Fatal("intact draft not held")
	}
}

func TestAVeryShortPromptIsNotMatched(t *testing.T) {
	if ComposerHoldsPrompt("claude", fx(t, "claude_unsent_prompt.txt"), "試") {
		t.Fatal("held")
	}
}

func TestAMidToolCallScreenIsNotAnAnswer(t *testing.T) {
	for _, s := range []string{
		"Running 1 shell command…\n\nTip: Run /install-slack-app to use it",
		"Running 4 shell commands…",
		"  Running 1 shell command…  \n  esc to interrupt  ",
	} {
		if !IsToolProgress(s) {
			t.Fatalf("%q", s)
		}
	}
}

func TestARealReplyIsStillStored(t *testing.T) {
	for _, s := range []string{
		"Ran 4 shell commands\n\n已追加給同一個 agent 一起做。",
		"我會 Running 1 shell command… 之後再回報結果",
		"Tip: Run /ultrareview for a cloud-based review",
		"",
	} {
		if IsToolProgress(s) {
			t.Fatalf("%q", s)
		}
	}
}

func TestTheUsersOwnPromptDoesNotComeBackAsTheReply(t *testing.T) {
	scraped, _ := screen.CleanScreen("claude", fx(t, "echoed_back.txt"))
	if got := StripEchoedPrompt(scraped, fx(t, "sent.txt")); got != "" {
		t.Fatalf("got %q", got)
	}
}

func TestStripEchoedPromptKeepsARealReply(t *testing.T) {
	text := "1 沒事 bot 不會需要停止的動作\n2 執行中 能夠show session name agent取的名字\n好的，我來處理。"
	if got := StripEchoedPrompt(text, fx(t, "sent.txt")); got != "好的，我來處理。" {
		t.Fatalf("got %q", got)
	}
}

func TestAPromptShreddedOneGlyphPerLineIsStillRecognisedAsTheEcho(t *testing.T) {
	sent := "不要依剩餘量重排 固定 cc0 cc1 codex grok"
	shredded := "要\n依\n剩\n餘\n量\n重\n排\n固\n定\nc\nc\n0\nc\nc\n1\nc\no\nd\ne\nx\ng\nr\no\nk"
	if got := StripEchoedPrompt(shredded, sent); got != "" {
		t.Fatalf("got %q", got)
	}
	if got := StripEchoedPrompt(shredded+"\n好\n的", sent); got != "好\n的" {
		t.Fatalf("with reply %q", got)
	}
}

func TestTheSquashedStripDoesNotEatAReplyThatMerelyStartsAlike(t *testing.T) {
	text := "不要這樣做，我改用別的方法。"
	if got := StripEchoedPrompt(text, fx(t, "sent.txt")); got != text {
		t.Fatalf("got %q", got)
	}
	if got := StripEchoedPrompt("PONG", "hi"); got != "PONG" {
		t.Fatalf("got %q", got)
	}
}

func TestShreddedOutputIsRecognised(t *testing.T) {
	if !IsShredded("要\n依\n剩\n餘\n量\n重\n排\n固\n定") {
		t.Fatal("column not shredded")
	}
	if IsShredded("好的，我來處理。\n第一步：讀設定。\n第二步：改程式。") {
		t.Fatal("prose shredded")
	}
	if IsShredded("要\n依\n剩") {
		t.Fatal("three rows shredded")
	}
}

func TestStripEchoedPromptLeavesAPartialMatchAlone(t *testing.T) {
	text := "1 沒事 bot 不會需要停止的動作\n好的，我來處理。"
	if got := StripEchoedPrompt(text, fx(t, "sent.txt")); got != text {
		t.Fatalf("got %q", got)
	}
	if got := StripEchoedPrompt("PONG", "ping"); got != "PONG" {
		t.Fatalf("got %q", got)
	}
}

func TestAPaneTooNarrowToReadIsRecognised(t *testing.T) {
	if !IsShredded("要\n依\n剩\n餘\n量\n重\n排\n固\n定\nc\nc\n0\nHelp impro\n") {
		t.Fatal("narrow")
	}
	if IsShredded("好的，我來處理。\n改了三個檔案：\n- a.rs\n- b.rs\n- c.rs\n都跑過測試了。\n") {
		t.Fatal("prose")
	}
	if IsShredded("好\n的\n") {
		t.Fatal("two rows")
	}
	if !IsShredded("381K\n❯\n█\n█\n▼\nHel\nOff\nby\ndef\nau…\n") {
		t.Fatal("real narrow")
	}
	if IsShredded("已修好。\n改了 db.rs。\n測試全過。\n沒有其他影響。\n重啟後生效。\n請確認。\n") {
		t.Fatal("short prose")
	}
}

func TestLiveActivityReadsGrokEventRows(t *testing.T) {
	s, ok := LiveActivity(nil, "grok", fx(t, "grok_screen.txt"))
	some(t, s, ok, "Thought for 0.1s", "grok")
}

func TestLiveActivityReadsAgySpinnerRowAndBackgroundTasks(t *testing.T) {
	s, ok := LiveActivity(nil, "agy", fx(t, "agy_reading.txt"))
	some(t, s, ok, "Reading file... · 1 個背景工作", "agy")
}

func TestLiveActivityFallsBackToAgyRunningRow(t *testing.T) {
	s, ok := LiveActivity(nil, "agy", "> go\n● Running (cd x && cargo test -p a -- b::) (ctrl+o to expand)\n────\nGemini 4 Neon · medium · /tasks\n")
	some(t, s, ok, "Running cd x && cargo test -p a -- b::", "running")
	s, ok = LiveActivity(nil, "agy", "> go\nGemini 4 Neon · medium · 2 task(s) · /tasks\n")
	none(t, s, ok, "tasks only")
}

func TestLiveActivityForAgyIgnoresRowsBeforeThePromptEcho(t *testing.T) {
	s, ok := LiveActivity(nil, "agy", "⢿  Reading old...\n> 新問題\n● Ran (ls)\n")
	none(t, s, ok, "old rows")
}

func TestTheGrokOptInBannerIsNotContent(t *testing.T) {
	screen := "❯ fix ui\n\n  Help improve Grok                                    [Opt out] [Opt in]\n  Off by default. Opt-in to allow SpaceXAI to retain coding data, e.g.,\n  prompts, traces, & metrics, for training and debugging purposes.\n  Change anytime via settings.\n  Read Terms and Privacy Policy.\n\n  ╭──────────────────────────────╮\n  │ ❯                            │\n  ╰──────── Grok 4.6 (low) ──────╯\n\n  Shift+Tab:mode  │  Ctrl+.:shortcuts\n"
	if s, ok := LiveReply("grok", screen); ok && strings.TrimSpace(s) != "" {
		t.Fatalf("banner is a reply: %q", s)
	}
	if !composer.PaneAwaitsInput("grok", screen) {
		t.Fatal("grok does not await input")
	}
}

func TestNonASCIICodexWorkingElapsedTokensDoNotPanicTheBusyCheck(t *testing.T) {
	for _, screen := range []string{"• 已修好 (見說明 • 細節) 完成", "• Working (🤖 • esc to interrupt)"} {
		if PaneStillBusy(nil, screen) {
			t.Fatalf("busy: %q", screen)
		}
	}
}

func TestAStatusRowIsBusyOnTheRealWorkingScreens(t *testing.T) {
	working := fx(t, "codex-0.155-working.txt")
	if !PaneStillBusy(nil, working) {
		t.Fatal("summary off")
	}
	if !PaneStillBusy(nil, fx(t, "codex-0.155-working-summary.txt")) {
		t.Fatal("summary on")
	}
	if PaneStillBusy(nil, fx(t, "codex-0.155-finished.txt")) || PaneStillBusy(nil, fx(t, "codex-0.155-idle.txt")) {
		t.Fatal("finished or idle busy")
	}
	for _, header := range []string{"Planning the fix for the poller", "Compacting context", "Reading `screen.rs` (again)"} {
		screen := strings.Replace(working, "Working (0s • esc to interrupt)", header+" (12s • esc to interrupt)", 1)
		if !PaneStillBusy(nil, screen) {
			t.Fatalf("%s", header)
		}
	}
	for _, yes := range []string{
		"• Reviewing the diff (1m 05s • esc to interrupt) · 2 background terminals running\n",
		"• Reviewing (1h 02m 03s • ctrl + c to interrupt)\n",
	} {
		if !PaneStillBusy(nil, yes) {
			t.Fatalf("%q", yes)
		}
	}
	for _, no := range []string{"• Ran cargo test (4 passed)\n", "• The fix (see above • done) is in.\n"} {
		if PaneStillBusy(nil, no) {
			t.Fatalf("%q", no)
		}
	}
}

func TestLiveReplyOfAThinkingOnlyFrameIsNone(t *testing.T) {
	s, ok := LiveReply("claude", fx(t, "thinking_only.txt"))
	none(t, s, ok, "thinking only")
	s, ok = LiveReply("claude", fx(t, "boogieing.txt"))
	none(t, s, ok, "boogieing")
}

func TestLiveReplyStillWinsOnceThereIsOutput(t *testing.T) {
	s, ok := LiveReply("claude", "❯ Reply with PONG\n⏺ PONG\n✻ Cooked for 5s\n──────\n❯\n")
	some(t, s, ok, "PONG", "reply")
}

func TestLiveRetryReadsTheMuse503LoopForMuseClaudeAndClaudeAlike(t *testing.T) {
	screen := fx(t, "muse-claude-503-retry-attempt-23.txt")
	for _, kind := range []string{"claude", "muse-claude"} {
		r, ok := LiveRetry(kind, screen)
		if !ok || r.Status != 503 || r.Attempt != 23 || r.Max != 300 || !r.Sustained() {
			t.Fatalf("%s: %+v %v", kind, r, ok)
		}
		s, ok := LiveAlert(kind, screen)
		some(t, s, ok, "503 Facebook | Error · retrying in 15s · attempt 23/300", kind)
	}
	if _, ok := LiveRetry("codex", screen); ok {
		t.Fatal("codex read a claude retry row")
	}
}

func TestLiveRetryIgnoresARecoveredRetryAndAQuotedRow(t *testing.T) {
	if _, ok := LiveRetry("claude", fx(t, "claude-2.1.337-retry-recovered.txt")); ok {
		t.Fatal("recovered screen still retrying")
	}
	reply := "❯ 看一下 log\n⏺ 日誌裡有這行：\n  ✻ 503 Facebook | Error · retrying in 15s · attempt 23/300\n\n❯ \n"
	if _, ok := LiveRetry("muse-claude", reply); ok {
		t.Fatal("quoted row counted")
	}
}
