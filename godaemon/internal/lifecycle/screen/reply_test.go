package screen

import (
	"errors"
	"os"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/composer"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports/portstest"
)

func readFixture(t *testing.T, name string) string {
	t.Helper()
	raw, err := os.ReadFile("testdata/" + name)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

const notLoggedIn = " ▐▛███▛█   Claude Code v2.1.261\n▝▜██████▀  Haiku 4.5 · API Usage Billing\n  ▝▝ ▝▝    ~/project/sample-agents/projects/pt\n\n ⚠ AGENTS.md is over the 40.0k-char limit (57.0k chars) · /memory to free up context\n\n❯ echo 1\n  ⎿  Not logged in · Please run /login\n   · Run in another terminal: security unlock-keychain\n\n✻ Worked for 0s · done 1:07 AM\n────────────────────────────────────────────\n❯\n────────────────────────────────────────────\n  tony. | pt | HAI4.5 | 5h:- | 7d:-\n  ⏵⏵ bypass permissions on (shift+tab to cycle) · ← for agents\n"

const codexIdleSplash = "╭────────────────────────────────────────────╮\n│ >_ OpenAI Codex (v0.153.4)                  │\n│                                            │\n│ model:        gpt-5.6-luna max  fast   /model to change\n│ directory:    ~/project/sample-agents/projects/pt\n│ permissions:  YOLO mode\n╰────────────────────────────────────────────╯\n\n  Tip: Type / to open the command popup; Tab autocompletes slash commands.\n\n• You have 1 usage limit reset available. Run /usage to use one.\n\n› Ask Codex to do anything\n\ngpt-5.6-luna max fast · ~/project/sample-agents/projects/pt · Context 0% used · 5h 100% left\n"

const twoTurns = "❯ echo 1\n⏺ FIRST-ANSWER\n\n❯ echo 2\n  ⎿  Not logged in · Please run /login\n\n✻ Worked for 0s\n────────────────────────────────────────────\n❯\n"

const grokScreen = "  /private/tmp/scratch/grok-ws                                       15K / 500K\n\n     ❯ Reply with exactly GROK-OK                                        2:09 AM\n                                                                                █\n     ◆ user_prompt_submit  [hooks: 1]                                           █\n     ◆ Thought for 0.1s                                                         █\n                                                                                █\n     GROK-OK                                                             2:09 AM   █\n                                                                                █\n     Worked for 3.6s                                        stop  [hooks: 2]   █\n                                                                                █\n\n  Help improve Grok                                       [Opt out] [Opt in]\n  Off by default. Opt-in to allow SpaceXAI to retain coding data. Change anytime via\n  settings.\n  Read Terms and Privacy Policy.\n\n  ╭──────────────────────────────────────────────────────────────────────────╮\n  │ ❯                                                                        │\n  ╰──────────────────────────────── Grok 4.6 (low) · always-approve ─╯\n\n  Shift+Tab:mode  │  Ctrl+.:shortcuts\n"

const grokScreenNarrow = "   main ~/project/agents-manager                                15K / 500K\n     ❯ Reply with exactly GROK-FALLBACK                           2:20 AM\n                                                                            █\n     ◆ user_prompt_submit  [hooks: 1]                                       █\n     ◆ Thought for 0.3s                                                     █\n     GROK-FALLBACK                                                2:20 AM   █\n     Worked for 3.3s                                     stop  [hooks: 2]   █\n  Help improve Grok                                      [Opt out] [Opt in]\n  Off by default. Opt-in to allow SpaceXAI to retain coding data, e.g.,\n  prompts, traces, & metrics, for training and debugging purposes.\n  Change anytime via settings.\n  Read Terms and Privacy Policy.\n  ╭───────────────────────────────────────────────────────────────────────╮\n  │ ❯                                                                     │\n  ╰──────────────────────────────────── Grok 4.5 (high) · always-approve ─╯\n  Shift+Tab:mode  │  Ctrl+.:shortcuts\n"

func TestCodexUsageNoticeCaptureAndIdleSplash(t *testing.T) {
	if got := CodexUsageNoticeLines(codexIdleSplash); len(got) != 1 || !strings.Contains(strings.ToLower(got[0]), "usage limit reset") {
		t.Fatalf("notice: %q", got)
	}
	if got, ok := clean(t, "codex", codexIdleSplash); ok {
		t.Fatalf("idle splash became a reply: %q", got)
	}
	if got, ok := extractOf(t, "codex", codexIdleSplash); ok {
		t.Fatalf("idle splash extracted as reply: %q", got)
	}
	if _, ok := LastPromptEchoText("codex", codexIdleSplash); ok {
		t.Fatal("idle splash read as user prompt")
	}
}

func TestAClaudeNotLoggedInCleansToTheToolResultOnly(t *testing.T) {
	got, ok := clean(t, "claude", notLoggedIn)
	if !ok || got != "Not logged in · Please run /login" {
		t.Fatalf("got %q ok=%v", got, ok)
	}
}

func TestExtractReplyIgnoresThePreviousTurnForCodexStyleScreens(t *testing.T) {
	if got, ok := clean(t, "claude", twoTurns); !ok || got != "Not logged in · Please run /login" {
		t.Fatalf("got %q ok=%v", got, ok)
	}
	if got, ok := LastPromptEchoText("claude", twoTurns); !ok || got != "echo 2" {
		t.Fatalf("echo %q ok=%v", got, ok)
	}
}

func TestAQuotedPromptRowInAClaudeReplyKeepsTheWholeReply(t *testing.T) {
	got, ok := clean(t, "claude", "❯ 怎麼跑測試\n⏺ 執行：\n  ❯ npm test\n  PASS\n結論：全綠。\n")
	if !ok || !strings.Contains(got, "執行：") || !strings.Contains(got, "結論：全綠。") {
		t.Fatalf("got %q", got)
	}
}

func TestAPastedScreenQuotedInTheComposerDraftIsNotTheEcho(t *testing.T) {
	raw := readFixture(t, "claude-2.1.281-paste-child-blocked-notice.ansi")
	var plain []string
	for _, l := range composer.Lines(raw) {
		plain = append(plain, composer.StripANSI(l))
	}
	text := strings.Join(plain, "\n")
	if got, ok := LastPromptEchoText("claude", text); ok {
		t.Fatalf("quoted row became the echo: %q", got)
	}
	if AfterLastPromptEcho("claude", composer.Lines(text)) != 0 {
		t.Fatal("echo index not zero")
	}
}

func TestTheSubmittedNoticeWithAQuotedScreenIsEchoedByItsFirstLine(t *testing.T) {
	screen := "❯ [daemon 自動通知] 子 agent fable 停在 blocked\n\n  以下是原文：\n  ```text\n  ❯ 請讀 /tmp/x.md\n  ❯ Switch to O…\n  ```\n\n⏺ 收到，我去看。\n"
	echo, ok := LastPromptEchoText("claude", screen)
	if !ok {
		t.Fatal("no echo")
	}
	if !strings.HasPrefix(echo, "[daemon 自動通知] 子 agent fable 停在 blocked") || strings.Contains(echo, "Switch to O") {
		t.Fatalf("echo %q", echo)
	}
}

func TestCodexReplyWhoseFirstContinuationIsADirectoryTreeIsNotAToolCell(t *testing.T) {
	screen := "› 看結構\n\n• 專案結構如下：\n  └── src/\n      └── main.rs\n\n› Ask Codex to do anything\n"
	if got, ok := extractOf(t, "codex", screen); !ok || got != "專案結構如下：\n  └── src/\n      └── main.rs" {
		t.Fatalf("got %q ok=%v", got, ok)
	}
	with := "› 跑\n\n• Ran ls\n  └ a.txt\n\n• 只有一個檔案。\n"
	if got, ok := extractOf(t, "codex", with); !ok || got != "只有一個檔案。" {
		t.Fatalf("tool case: %q ok=%v", got, ok)
	}
}

func TestGrokReplyLinesThatStartLikeItsChromeAreKept(t *testing.T) {
	screen := "  /tmp/ws                                       15K / 500K\n     ❯ 介紹\n\n     ◆ Thought for 0.1s\n\n     Grok Build 是 xAI 的終端 agent。\n     Worked for three days on this feature.\n\n     Worked for 3.6s                                        stop  [hooks: 2]\n  ╭──────╮\n  │ ❯    │\n  ╰──────╯\n"
	got, ok := clean(t, "grok", screen)
	if !ok {
		t.Fatal("no reply")
	}
	if !strings.Contains(got, "Grok Build 是 xAI 的終端 agent。") || !strings.Contains(got, "Worked for three days on this feature.") {
		t.Fatalf("prose dropped: %q", got)
	}
	if strings.Contains(got, "Worked for 3.6s") {
		t.Fatalf("footer kept: %q", got)
	}
}

func TestGrokChromeRulesDoNotApplyToOtherProviders(t *testing.T) {
	text := "\ue0a0 main ~/project/agents-manager\nComing from Claude Code? Resume your session from moments ago using ctrl+u"
	for _, kind := range []string{"claude", "codex"} {
		got, ok := clean(t, kind, text)
		if !ok || got != text {
			t.Fatalf("provider %s: %q ok=%v", kind, got, ok)
		}
	}
}

func TestGrokBannerIsSkippedAsABlock(t *testing.T) {
	if got, ok := clean(t, "grok", grokScreenNarrow); !ok || got != "GROK-FALLBACK" {
		t.Fatalf("got %q ok=%v", got, ok)
	}
}

func TestGrokReplyComesFromCleanScreen(t *testing.T) {
	if got, ok := clean(t, "grok", grokScreen); !ok || got != "GROK-OK" {
		t.Fatalf("got %q ok=%v", got, ok)
	}
	if _, ok := extractOf(t, "grok", grokScreen); ok {
		t.Fatal("grok has no marker; extract must be none")
	}
}

func TestCodexReplyKeepsProseAndBulletedListItems(t *testing.T) {
	got, ok := extractOf(t, "codex", readFixture(t, "codex-0.157-reply-bullets.txt"))
	want := "這次修正包含三個部分：\n  保留說明與細節。\n\n• 第一項：保留清單的第一項。\n• 第二項：保留清單的第二項。\n• 第三項：保留最後一項。"
	if !ok || got != want {
		t.Fatalf("got %q ok=%v", got, ok)
	}
}

func TestCodexReplyKeepsMermaidBoxDrawingLines(t *testing.T) {
	got, ok := extractOf(t, "codex", readFixture(t, "codex-0.158-mermaid-boxed-flowchart.txt"))
	want := "流程如下：\n\n  ╭────────╮\n  │ 收到請求 │\n  ╰────┬───╯\n       │\n  ╭────▼────╮\n  │ 判斷流程 │\n  ╰────┬────╯\n       ├── 是 ──▶ 完成\n       └── 否 ──▶ 修正\n\n圖後文字仍屬於回覆。"
	if !ok || got != want {
		t.Fatalf("got %q ok=%v", got, ok)
	}
}

func TestCodexFailedAndInterruptedStreamsKeepOnlyThePartialBody(t *testing.T) {
	interrupted := "› 請整理計畫\n\n• Proposed Plan\n\n  Intro.\n  $$\n  \\frac{a+b}{c}\n\n■ Conversation interrupted - tell the model what to do differently."
	if got, ok := extractOf(t, "codex", interrupted); !ok || got != "Proposed Plan\n\n  Intro.\n  $$\n  \\frac{a+b}{c}" {
		t.Fatalf("interrupted: %q ok=%v", got, ok)
	}
	failed := "› 修正連線錯誤\n\n• 已確認重試流程。\n• API Error: Connection lost mid-response."
	if got, ok := extractOf(t, "codex", failed); !ok || got != "已確認重試流程。" {
		t.Fatalf("failed: %q ok=%v", got, ok)
	}
	if got, ok := clean(t, "codex", "■ Server error\n›\n"); ok {
		t.Fatalf("failure notice is not a partial answer: %q", got)
	}
	subagent := "› 檢查 PR\n\n• The top is PR #42.\n\n  Branch: feature/rollout.\n• Completed `/root/stack_tip`\n■ Conversation interrupted."
	if got, ok := extractOf(t, "codex", subagent); !ok || got != "The top is PR #42.\n\n  Branch: feature/rollout." {
		t.Fatalf("subagent: %q ok=%v", got, ok)
	}
}

func TestCodexToolCellsAreNotTheAnswer(t *testing.T) {
	real := readFixture(t, "codex-0.155-tool-rows-share-the-answer-marker.txt")
	reply, ok := extractOf(t, "codex", real)
	if !ok {
		t.Fatal("no reply")
	}
	want := "網頁已改成在 bot 設定與額度未登入提示中開獨立 CLI 登入，並保留原 bot pane；cc1 目前仍回報 loggedIn: false，因為 OAuth 授權碼尚未回填到登入 shell w168:pG9。程式驗證正在跑，授權完成後我會再核對 w16J:pF。"
	if reply != want {
		t.Fatalf("reply %q", reply)
	}
	whole, ok := clean(t, "codex", real)
	if !ok {
		t.Fatal("no clean reply")
	}
	for _, junk := range []string{"Ran rtk", "└", "rsync", "+11 lines", "Conversation interrupted"} {
		if strings.Contains(reply, junk) || strings.Contains(whole, junk) {
			t.Fatalf("tool output leaked: %q", junk)
		}
	}
}

func TestCodex0157StartupFrameIsNotATurn(t *testing.T) {
	startup := readFixture(t, "codex-0.157-startup.txt")
	if got, ok := clean(t, "codex", startup); ok {
		t.Fatalf("clean: %q", got)
	}
	if got, ok := extractOf(t, "codex", startup); ok {
		t.Fatalf("extract: %q", got)
	}
	if _, ok := LastPromptEchoText("codex", startup); ok {
		t.Fatal("startup read as prompt")
	}
}

func TestCodexFinishedScreenDoesNotKeepTheCompletionLine(t *testing.T) {
	finished := readFixture(t, "codex-0.155-finished.txt")
	if !strings.Contains(finished, "  done Aug 2 at 3:00 AM") {
		t.Fatal("fixture lacks completion line")
	}
	if got, ok := extractOf(t, "codex", finished); !ok || got != "CODEX OK" {
		t.Fatalf("extract %q ok=%v", got, ok)
	}
	cleaned, ok := clean(t, "codex", finished)
	if !ok || strings.Contains(cleaned, "done") || strings.Contains(cleaned, "Worked for") || !strings.Contains(cleaned, "CODEX OK") {
		t.Fatalf("clean %q ok=%v", cleaned, ok)
	}
}

func TestAReplyLineThatOnlyLooksLikeACompletionLineIsKept(t *testing.T) {
	screen := "› when?\n\n• It finished:\n  done 3:24 PM\n  and then it stopped.\n\n  done 3:25 PM\n\n› Ask Codex to do anything\n\n  gpt-6-astra low · ~/project/agents-manager · Context 3% used · 5h 82% left · weekly 97% left\n"
	if got, ok := extractOf(t, "codex", screen); !ok || got != "It finished:\n  done 3:24 PM\n  and then it stopped." {
		t.Fatalf("got %q ok=%v", got, ok)
	}
}

func TestCodexCompletionLineIsRecognisedAndNothingElseIs(t *testing.T) {
	for _, c := range []string{
		"done 3:24 PM",
		"Worked for 2m 5s · done 3:24 PM",
		"done Sep 6 at 2:32 PM",
		"done Aug 2 at 3:00 AM",
		"Worked for 1h 2m 3s · done Sep 6, 2000 at 2:32 PM",
		"Worked for 2m 5s",
		"Worked for 2m 5s · done 12:05 AM · Local tools: 2 calls (1.2s)",
	} {
		if !IsCodexCompletionLine(c) {
			t.Fatalf("not recognised: %q", c)
		}
		if !IsCodexCompletionLine("  " + c + "  ") {
			t.Fatalf("indented not recognised: %q", c)
		}
	}
	for _, not := range []string{
		"done",
		"done soon",
		"done 3:24",
		"done 13:24 PM",
		"done 3:4 PM",
		"Done 3:24 PM",
		"done Sept 6 at 2:32 PM",
		"done Sep 6 2000 at 2:32 PM",
		"Worked for the team · done 3:24 PM",
		"Worked for 2 minutes",
		"• done 3:24 PM",
		"The job was done 3:24 PM",
	} {
		if IsCodexCompletionLine(not) {
			t.Fatalf("wrongly recognised: %q", not)
		}
	}
}

func TestNonASCIICodexDurationsAreRejected(t *testing.T) {
	for _, d := range []string{"2m 見說明", "2m 🤖"} {
		if IsCodexDuration(d) {
			t.Fatalf("accepted %q", d)
		}
	}
	for _, line := range []string{"Worked for 兩個小時 on it", "Worked for 2m 🤖 on it"} {
		if IsCodexCompletionLine(line) {
			t.Fatalf("accepted %q", line)
		}
	}
}

func TestCodexInlineBannerOnTheSafetyRecourseSnapshotIsNotABanner(t *testing.T) {
	lines := composer.Lines(readFixture(t, "codex-upstream-safety-recourse-picker.txt"))
	if _, _, ok := codexInlineBanner(lines); ok {
		t.Fatal("picker read as banner")
	}
	for _, l := range lines {
		if IsCodexIdlePrompt(l) {
			t.Fatalf("picker row read as idle prompt: %q", l)
		}
	}
}

func TestAnInformationBannerWithoutActionsIsNotTheReply(t *testing.T) {
	screen := "› Reply with exactly: CODEX OK\n\n• CODEX OK\n\n\n  Heads up\n  Something changed on your account.\n\n  esc to dismiss · type to continue\n\n› Ask Codex to do anything\n"
	if got, ok := extractOf(t, "codex", screen); !ok || got != "CODEX OK" {
		t.Fatalf("extract %q ok=%v", got, ok)
	}
	got, _ := clean(t, "codex", screen)
	if strings.Contains(got, "Heads up") {
		t.Fatalf("banner in clean: %q", got)
	}
}

func TestAReplyQuotingTheBannerIsLeftAlone(t *testing.T) {
	screen := "› 貼一下提醒的原文\n\n• 原文如下：\n  Keep using Daybreak mode\n  Press a number to choose · esc to dismiss · type to continue\n\n› Ask Codex to do anything\n"
	if _, _, ok := codexInlineBanner(composer.Lines(screen)); ok {
		t.Fatal("quoted banner read as banner")
	}
	if got, ok := extractOf(t, "codex", screen); !ok || !strings.Contains(got, "Press a number to choose") {
		t.Fatalf("extract %q ok=%v", got, ok)
	}
	bannerText := readFixture(t, "codex-0.159.3-security-setup-banner.txt")
	banner := composer.Lines(bannerText)
	lo, hi, ok := codexInlineBanner(banner)
	if !ok {
		t.Fatal("banner not recognised")
	}
	if strings.TrimSpace(banner[lo]) != "Keep using Daybreak mode" || !strings.HasPrefix(banner[hi], "› Ask Codex") {
		t.Fatalf("range %d..%d", lo, hi)
	}
}

func TestBulletedReplyRowWithAPathIsContentNotTheStatusRow(t *testing.T) {
	for _, row := range []string{"- 設定檔 · ~/.codex/config.toml 已更新", "- agents-manager · ~/project/agents-manager 是根目錄"} {
		if isCodexStatusRow(row) {
			t.Fatalf("status row: %q", row)
		}
	}
	screen := "› 專案在哪？\n• 三個位置：\n  - agents-manager · ~/project/agents-manager 是根目錄\n  - web · 前端介面\n\n› \n\n  gpt-6.1-sol default · ~/project/agents-manager\n"
	reply, ok := extractOf(t, "codex", screen)
	if !ok || !strings.Contains(reply, "- agents-manager · ~/project/agents-manager 是根目錄") {
		t.Fatalf("reply %q ok=%v", reply, ok)
	}
	if !isCodexStatusRow("  gpt-6.1-sol default · ~/project/agents-manager") {
		t.Fatal("real status row not recognised")
	}
}

func TestRealWarningFooterRowsAreChrome(t *testing.T) {
	for _, row := range []string{"  ? for shortcuts", "⚠ 1 warning · f2 to view", "  ⚠ 2 warnings · f2 to view", "  ? for shortcuts        ⚠ 2 warnings · f2 to view"} {
		if !IsNoise(row) {
			t.Fatalf("footer row: %q", row)
		}
	}
	for _, row := range []string{"There are 2 warnings · f2 to view", "? for shortcuts explains the UI"} {
		if isCodexStatusRow(row) {
			t.Fatalf("ordinary text: %q", row)
		}
	}
}

func TestWarningFooterDoesNotChangeTheReply(t *testing.T) {
	status := "  GPT-6.1-Sol default · ~/project/agents-manager · 接手修復 GitHub issue #1486"
	for _, footer := range []string{"  ? for shortcuts\n⚠ 1 warning · f2 to view", "  ? for shortcuts        ⚠ 2 warnings · f2 to view"} {
		screen := "› fix\n• 修復完成。\n\n› \n\n" + status + "\n" + footer + "\n"
		if got, ok := extractOf(t, "codex", screen); !ok || got != "修復完成。" {
			t.Fatalf("extract %q ok=%v", got, ok)
		}
		if got, ok := clean(t, "codex", screen); !ok || got != "• 修復完成。" {
			t.Fatalf("clean %q ok=%v", got, ok)
		}
		clipped := strings.Replace(screen, "\n› \n", "\n", 1)
		if got, ok := extractOf(t, "codex", clipped); !ok || got != "修復完成。" {
			t.Fatalf("clipped extract %q ok=%v", got, ok)
		}
	}
}

func TestIssue1664ScreenshotFooterIsNotAReply(t *testing.T) {
	shot := "› Ask Codex to do anything\n\nGPT-6-Astra high · ~/project/sample-agents/projects/rt · Context 72% used · weekly 74% left\n  ? for shortcuts\n⚠ 1 warning · f2 to view"
	if got, ok := clean(t, "codex", shot); ok {
		t.Fatalf("footer became reply: %q", got)
	}
	reply := "› fix\n• 修復完成。\n\n" + shot
	if got, ok := extractOf(t, "codex", reply); !ok || got != "修復完成。" {
		t.Fatalf("extract %q ok=%v", got, ok)
	}
}

func TestCodexWorkedForAndAgentShortcutsFooterIsNotAReply(t *testing.T) {
	snap := "› [lead 通知，不需回覆] 共用規則已新增（使用者 2026-11-14）：在 shell 解析 JSON 一律用 jq，不要用 python3。\n\n  Worked for 11s • 5:04 AM\n\n› Ask Codex to do anything\n\n  GPT-6.1-Sol low Fast · ~/project/agents-manager · 試用 Blaze 看是否更快\n  ← for agents · ? for shortcuts"
	if got, ok := clean(t, "codex", snap); ok {
		t.Fatalf("clean: %q", got)
	}
	if got, ok := extractOf(t, "codex", snap); ok {
		t.Fatalf("extract: %q", got)
	}
	withWarning := "  Worked for 11s • 5:04 AM\n\n  ← for agents · ? for shortcuts  ⚠ 1 warning · f2 to view"
	if got, ok := clean(t, "codex", withWarning); ok {
		t.Fatalf("warning clean: %q", got)
	}
	if got, ok := extractOf(t, "codex", withWarning); ok {
		t.Fatalf("warning extract: %q", got)
	}
}

func TestSyntheticCompactionKeepsTheLastAnswerWithoutInferringCompaction(t *testing.T) {
	compact := "• Old answer\nWorked for 21s • 11:03 AM\n• Context compacted · 1m 14s\nWorked for 1m 14s • 11:57 AM\n› \n"
	tail, ok := CodexCompactionTail(compact)
	if !ok {
		t.Fatal("no tail")
	}
	if got, ok := extractOf(t, "codex", tail); ok {
		t.Fatalf("tail extract: %q", got)
	}
	if got, ok := clean(t, "codex", tail); ok {
		t.Fatalf("tail clean: %q", got)
	}
	continued := strings.Replace(compact, "› \n", "• New answer\nWorked for 3s • 11:58 AM\n› \n", 1)
	if got, ok := extractOf(t, "codex", continued); !ok || got != "New answer" {
		t.Fatalf("continued extract %q ok=%v", got, ok)
	}
	if got, ok := clean(t, "codex", continued); !ok || got != "• New answer" {
		t.Fatalf("continued clean %q ok=%v", got, ok)
	}
}

func TestSyntheticNoEchoCompactionWordsRemainAnswersAfterACompletionRow(t *testing.T) {
	for _, answer := range []string{
		"Context compacted",
		"Context compacted successfully; here is the summary.",
		"Context compacted · 3s",
	} {
		screen := "Worked for 21s • 11:03 AM\n• " + answer + "\nWorked for 2s • 11:58 AM\n› \n"
		if got, ok := extractOf(t, "codex", screen); !ok || got != answer {
			t.Fatalf("extract %q ok=%v", got, ok)
		}
		if got, ok := clean(t, "codex", screen); !ok || got != "• "+answer {
			t.Fatalf("clean %q ok=%v", got, ok)
		}
	}
}

func TestSyntheticCompletionRowsInsideQuotedCodeAreNotCellBoundaries(t *testing.T) {
	screen := "• Example:\n  ```text\nWorked for 21s • 11:03 AM\n• Context compacted · 3s\n  ```\n  This is quoted data.\n› \n"
	got, ok := extractOf(t, "codex", screen)
	if !ok || !strings.HasPrefix(got, "Example:") {
		t.Fatalf("got %q ok=%v", got, ok)
	}
}

func TestSyntheticBulletCompletionIsChromeOnlyWithARealDurationAndClock(t *testing.T) {
	if !IsCodexCompletionLine("Worked for 21s • 11:03 AM") || !IsCodexCompletionLine("Worked for 1m 14s • 11:57 AM") {
		t.Fatal("real completion rejected")
	}
	if IsCodexCompletionLine("Worked for three days • on the fix") || IsCodexCompletionLine("Worked for 21s • not a clock") {
		t.Fatal("prose accepted")
	}
}

func TestClaudeSurveyAloneStoresNoReplyInCleanScreen(t *testing.T) {
	survey := readFixture(t, "claude-2.1.281-feedback-survey.txt")
	if got, ok := clean(t, "claude", survey); ok {
		t.Fatalf("survey became reply: %q", got)
	}
}

func clean(t *testing.T, kind, text string) (string, bool) {
	t.Helper()
	return CleanScreen(kind, text)
}

type stubClaudeParser struct {
	*portstest.FakeCaptureParser
}

func (stubClaudeParser) ExtractReply(screen string) (string, bool) {
	return "parsed:" + strings.TrimSpace(strings.SplitN(screen, "\n", 2)[0]), true
}

func extractOf(t *testing.T, kind, text string) (string, bool) {
	t.Helper()
	got, ok, err := ExtractReply(kind, text, nil)
	if err != nil {
		t.Fatal(err)
	}
	return got, ok
}

func TestClaudeExtractWithoutTheParserReturnsAnErrorNotAPanic(t *testing.T) {
	got, ok, err := ExtractReply("claude", "⏺ 回覆\n❯ \n", nil)
	if !errors.Is(err, ErrNoClaudeParser) {
		t.Fatalf("err %v", err)
	}
	if ok || got != "" {
		t.Fatalf("got %q ok=%v", got, ok)
	}
	for _, kind := range []string{"codex", "grok"} {
		if _, _, err := ExtractReply(kind, "• 回覆\n› \n", nil); err != nil {
			t.Fatalf("%s needs no parser: %v", kind, err)
		}
	}
}

func TestClaudeExtractUsesTheInjectedParser(t *testing.T) {
	got, ok, err := ExtractReply("claude", "⏺ 回覆一行\n❯ \n", stubClaudeParser{&portstest.FakeCaptureParser{}})
	if err != nil || !ok || got != "parsed:⏺ 回覆一行" {
		t.Fatalf("got %q ok=%v err=%v", got, ok, err)
	}
}
