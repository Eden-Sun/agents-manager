package tuiprompts

import (
	"strconv"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/claudemode"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/lcaux"
)

func assertNoDialogRecognised(t *testing.T, screen, why string) {
	t.Helper()
	if _, ok := DangerousRmPrompt(screen); ok {
		t.Errorf("%s: dangerous_rm", why)
	}
	if _, ok := PermissionPrompt(screen); ok {
		t.Errorf("%s: permission", why)
	}
	if AwaitsMenuChoice(screen) {
		t.Errorf("%s: awaits_menu_choice", why)
	}
	if IsSwitchModelDialog(screen) {
		t.Errorf("%s: switch_model", why)
	}
	if IsPlanApprovalDialog(screen) {
		t.Errorf("%s: plan", why)
	}
	if IsAutoModeOffer(screen) {
		t.Errorf("%s: auto_mode", why)
	}
	if IsSessionPausedMenu(screen) {
		t.Errorf("%s: session_paused", why)
	}
	if IsHeldMessagePrompt(screen) {
		t.Errorf("%s: held_message", why)
	}
}

func TestAQuotedDialogIntoTheComposerIsNotADialog(t *testing.T) {
	for _, fx := range []struct{ name, text string }{
		{"2.1.281", dangerousRm},
		{"2.1.289 countdown", mustFixture("testdata/claude-2.1.289-dangerous-rm-countdown-30rows.txt")},
	} {
		old := parentScreenWithTyped(fx.text)
		assertNoDialogRecognised(t, old, fx.name+" no-prefix quote in composer")
		if ScreenHasAnswerablePrompt(old) {
			t.Errorf("%s: typed text has nothing to answer", fx.name)
		}
		notice := parentScreenWithTyped(lcaux.AlertMessageFor("otafable", fx.text))
		assertNoDialogRecognised(t, notice, fx.name+" notice in composer")
		if ScreenHasAnswerablePrompt(notice) {
			t.Errorf("%s: a notice typed into the composer has nothing to answer", fx.name)
		}
	}
}

func TestARealDialogIsStillRecognisedAndItsViewIsUntouched(t *testing.T) {
	if DialogView(dangerousRm) != dangerousRm {
		t.Error("a real dialog's view should be unchanged")
	}
	if _, ok := DangerousRmPrompt(dangerousRm); !ok {
		t.Error("real dangerous rm should be recognised")
	}
	rule := strings.Repeat("─", 96)
	withEmptyComposerBelow := dangerousRm + "\n" + rule + "\n❯ \n" + rule + "\n"
	if _, ok := DangerousRmPrompt(withEmptyComposerBelow); ok {
		t.Error("空的輸入列＝沒有框在擋（既有規則）")
	}
}

func TestDangerousRmIsNotAPromptAfterAutoDeny(t *testing.T) {
	if _, ok := DangerousRmPrompt(dangerousRmAutoDenied); ok {
		t.Error("自動拒絕之後回到輸入列")
	}
}

func TestTheTwo2286DangerousRmPromptsReadTheCommandBetweenTheDashedRules(t *testing.T) {
	one, ok := DangerousRmPrompt(dangerousRm2286OneRow)
	if !ok {
		t.Fatal("2.1.286 單列指令")
	}
	if one.Warning != "Dangerous rm operation on statically-unresolvable target: command substitution output" {
		t.Errorf("one warning = %q", one.Warning)
	}
	if one.Target != "command substitution output" {
		t.Errorf("one target = %q", one.Target)
	}
	if one.Command != `rm -rf "$(echo tmpdir2)"` {
		t.Errorf("one command = %q", one.Command)
	}

	multi, ok := DangerousRmPrompt(dangerousRm2286Multiline)
	if !ok {
		t.Fatal("2.1.286 兩列指令")
	}
	if multi.Target != "command substitution output" {
		t.Errorf("multi target = %q", multi.Target)
	}
	if multi.Command != "touch m1.txt\nrm -rf \"$(echo tmpdir3)\"" {
		t.Errorf("multi command = %q", multi.Command)
	}
	if !AwaitsMenuChoice(dangerousRm2286OneRow) || !AwaitsMenuChoice(dangerousRm2286Multiline) {
		t.Error("2.1.286 dangerous rm frames should await a menu choice")
	}
}

func TestThe2289LongHeredocCommandAndCountdownAreRead(t *testing.T) {
	full, ok := DangerousRmPrompt(dangerousRm2289LongHeredoc)
	if !ok {
		t.Fatal("2.1.289 長 heredoc")
	}
	if !strings.HasPrefix(full.Warning, `Dangerous rm operation on possibly-empty variable path: "$S"/{gauth.url,gauth.log,glogin.mjs}`) {
		t.Errorf("warning prefix = %q", full.Warning)
	}
	if !strings.HasSuffix(full.Warning, "or use a literal path)") {
		t.Errorf("折行的第二列要接回：%q", full.Warning)
	}
	cmd := full.Command
	if !strings.HasPrefix(cmd, "S=$(mktemp -d)\npython3 - <<'EOF'\nimport json") {
		t.Errorf("command = %q", cmd)
	}
	if !strings.Contains(cmd, "\n    return json.load(") {
		t.Errorf("指令自己的縮排要留著：%q", cmd)
	}
	if !strings.Contains(cmd, "\nEOF\nrm -f ") || len(splitLines(cmd)) != 14 {
		t.Errorf("command shape = %q", cmd)
	}
	if full.CommandTruncated {
		t.Error("long heredoc should not be truncated")
	}

	cut, ok := DangerousRmPrompt(dangerousRm2289Countdown30rows)
	if !ok {
		t.Fatal("2.1.289 倒數＋矮 pane")
	}
	if !strings.HasSuffix(cut.Warning, "or use a literal path)") {
		t.Errorf("倒數那句不能被接進警語：%q", cut.Warning)
	}
	if strings.Contains(cut.Warning, "will automatically deny") {
		t.Errorf("warning carries countdown: %q", cut.Warning)
	}
	cmd = cut.Command
	if !strings.HasSuffix(cmd, "\nEOF\nrm -f \"$S\"/{gauth.url,gauth.log,glogin.mjs}") {
		t.Errorf("標題捲出畫面時仍要拿到指令後半段：%q", cmd)
	}
	if strings.Contains(cmd, "will automatically deny") || strings.Contains(cmd, "Dangerous rm") {
		t.Errorf("command carries chrome: %q", cmd)
	}
	if cut.CommandTruncated {
		t.Error("countdown frame should not be marked truncated")
	}

	seen := 0
	var kept []string
	for _, l := range splitLines(dangerousRm2289Countdown30rows) {
		drop := strings.TrimSpace(l) != "" && seen < 6
		if strings.TrimSpace(l) != "" {
			seen++
		}
		if !drop {
			kept = append(kept, l)
		}
	}
	topCut, ok := DangerousRmPrompt(strings.Join(kept, "\n"))
	if !ok {
		t.Fatal("頂端被截")
	}
	if !topCut.CommandTruncated {
		t.Error("標題與上緣虛線沒了，應標記被截")
	}
	if !strings.HasSuffix(topCut.Command, "rm -f \"$S\"/{gauth.url,gauth.log,glogin.mjs}") || strings.Contains(topCut.Command, "mktemp") {
		t.Errorf("後半段指令 = %q", topCut.Command)
	}
}

func TestThe2286PermissionPromptsAreOpenMenusAndNothingDaemonAnswers(t *testing.T) {
	for _, c := range []struct{ name, screen string }{
		{"bash", permission2286Bash},
		{"read 1 of 3", permission2286Read1Of3},
		{"read 2 of 3", permission2286Read2Of3},
		{"fetch", permission2286Fetch},
	} {
		if !AwaitsMenuChoice(c.screen) {
			t.Errorf("%s：等人選的選單", c.name)
		}
		if _, ok := DangerousRmPrompt(c.screen); ok {
			t.Errorf("%s：不是防誤刪框", c.name)
		}
		if IsSwitchModelDialog(c.screen) || IsAutoModeOffer(c.screen) || IsFeedbackSurvey(c.screen) {
			t.Errorf("%s: other dialog", c.name)
		}
		if IsSessionPausedMenu(c.screen) || StuckAtLogin(c.screen) || IsNotLoggedInReply(c.screen) {
			t.Errorf("%s: login/paused", c.name)
		}
	}
}

func TestThe2287DefaultModePermissionPromptsAreOpenMenusAndNothingDaemonAnswers(t *testing.T) {
	for _, c := range []struct{ name, screen string }{
		{"bash", permission2287Bash},
		{"write", permission2287Write},
		{"fetch", permission2287Fetch},
		{"mcp", permission2287Mcp},
	} {
		if !AwaitsMenuChoice(c.screen) {
			t.Errorf("%s：等人選的選單", c.name)
		}
		if _, ok := DangerousRmPrompt(c.screen); ok {
			t.Errorf("%s：不是防誤刪框", c.name)
		}
		if IsSwitchModelDialog(c.screen) || IsAutoModeOffer(c.screen) || IsFeedbackSurvey(c.screen) {
			t.Errorf("%s: other dialog", c.name)
		}
		if IsSessionPausedMenu(c.screen) || StuckAtLogin(c.screen) || IsNotLoggedInReply(c.screen) {
			t.Errorf("%s: login/paused", c.name)
		}
		if IsGrokTrustDialog(c.screen) || IsOnboardingTheme(c.screen) {
			t.Errorf("%s: trust/onboarding", c.name)
		}
	}
}

func TestThe2288ManualModeScreenIsAnIdleComposerNotADialog(t *testing.T) {
	manual := manualModeFinished2288
	rows := []string{
		"⏸ manual mode on · ← for agents",
		"⏸ manual mode on · ? for shortcuts",
		"⏸ plan mode on (shift+tab to cycle) · ← for agents",
		"⏵⏵ accept edits on (shift+tab to cycle) · ← for agents",
		"⏵⏵ bypass permissions on (shift+tab to cycle)",
	}
	original := rows[0]
	for _, row := range rows {
		screen := strings.ReplaceAll(manual, original, row)
		var tail []string
		for _, l := range splitLines(screen) {
			if strings.TrimSpace(l) != "" {
				tail = append(tail, l)
			}
		}
		if !claudemode.IsModeRow(tail[len(tail)-1]) {
			t.Errorf("%s: last row should be the mode row", row)
		}
		if !ComposerIsIdle(tail) {
			t.Errorf("%s：輸入列空著", row)
		}
		if AwaitsMenuChoice(screen) {
			t.Errorf("%s: awaits menu", row)
		}
		if _, ok := PermissionPrompt(screen); ok {
			t.Errorf("%s: permission", row)
		}
		if _, ok := DangerousRmPrompt(screen); ok {
			t.Errorf("%s: dangerous rm", row)
		}
		if IsSwitchModelDialog(screen) || IsAutoModeOffer(screen) || IsFeedbackSurvey(screen) {
			t.Errorf("%s: dialog", row)
		}
		if IsSessionPausedMenu(screen) || IsHeldMessagePrompt(screen) || StuckAtLogin(screen) {
			t.Errorf("%s: paused/held/login", row)
		}
		if IsLoginMenu(screen) || IsOnboardingTheme(screen) || IsNotLoggedInReply(screen) {
			t.Errorf("%s: login/onboarding", row)
		}
		if IsGrokTrustDialog(screen) {
			t.Errorf("%s: grok trust", row)
		}
		if _, ok := UpdateNotice(screen); ok {
			t.Errorf("%s: update notice", row)
		}
	}
}

func TestAClaudePermissionMenuIsRecognisedWithItsTool(t *testing.T) {
	cases := []struct {
		name, screen, tool string
	}{
		{"2.1.287 bash", permission2287Bash, "Bash"},
		{"2.1.287 write", permission2287Write, "Write"},
		{"2.1.287 fetch", permission2287Fetch, "Fetch"},
		{"2.1.287 mcp", permission2287Mcp, "MCP"},
		{"2.1.286 bash", permission2286Bash, "Bash"},
		{"2.1.286 read 1/3", permission2286Read1Of3, "Read"},
		{"2.1.286 read 2/3", permission2286Read2Of3, "Read"},
		{"2.1.286 fetch", permission2286Fetch, "Fetch"},
	}
	for _, c := range cases {
		if got, ok := PermissionPrompt(c.screen); !ok || got != c.tool {
			t.Errorf("%s: PermissionPrompt = %q, %v; want %q", c.name, got, ok, c.tool)
		}
	}
	for _, c := range []struct{ name, screen string }{
		{"dangerous rm", dangerousRm},
		{"session paused", sessionPaused},
		{"auto mode", autoMode},
		{"idle", idleClaude},
		{"empty", ""},
	} {
		if _, ok := PermissionPrompt(c.screen); ok {
			t.Errorf("%s：不是一般權限框", c.name)
		}
	}
	quoted := "⏺ 剛才停在：\n  Bash command\n  Do you want to proceed?\n  1. Yes\n  2. No\n" + idleClaude
	if _, ok := PermissionPrompt(quoted); ok {
		t.Error("quoted permission menu over idle composer is not a prompt")
	}

	var earlierLines []string
	for _, l := range splitLines(permission2287Bash) {
		earlierLines = append(earlierLines, "  "+l)
	}
	earlier := strings.Join(earlierLines, "\n")
	writeLines := splitLines(permission2287Write)
	first := -1
	for i, l := range writeLines {
		if strings.HasPrefix(strings.TrimLeft(l, " \t"), "❯ 1.") {
			first = i
			break
		}
	}
	if first < 0 {
		t.Fatal("Write fixture choice missing")
	}
	partialWrite := strings.Join(writeLines[first:], "\n")
	screen := "⏺ Earlier output quoted this Bash permission menu:\n" + earlier + "\n\n" + partialWrite
	if _, ok := PermissionPrompt(screen); ok {
		t.Error("標題不在最新 menu viewport 時不能把舊引文分類成 Bash")
	}
	twoVisible := "⏺ Earlier output quoted this Bash permission menu:\n" + earlier + "\n\n" + permission2287Write
	if got, ok := PermissionPrompt(twoVisible); !ok || got != "Write" {
		t.Errorf("two visible menus: got %q, %v; want Write", got, ok)
	}
}

func TestThe2287ToolUseHeldMessageAndQueuedPromptsAreToldApart(t *testing.T) {
	cases := []struct {
		name, screen, tool string
	}{
		{"websearch", permission2287Websearch, "Web Search"},
		{"mcp", permission2287Mcp, "MCP"},
		{"bash queue first", permission2287BashQueueFirst, "Bash"},
		{"bash queue second", permission2287BashQueueSecond, "Bash"},
		{"read 1/3", permission2287Read1Of3, "Read"},
		{"read 2/3", permission2287Read2Of3, "Read"},
		{"bash with held queued", permission2287BashWithHeldQueued, "Bash"},
		{"held message", heldMessage2287, "Held message"},
	}
	for _, c := range cases {
		if got, ok := PermissionPrompt(c.screen); !ok || got != c.tool {
			t.Errorf("%s: PermissionPrompt = %q, %v; want %q", c.name, got, ok, c.tool)
		}
		if !AwaitsMenuChoice(c.screen) {
			t.Errorf("%s：等人選，不是回合結束", c.name)
		}
		if _, ok := DangerousRmPrompt(c.screen); ok {
			t.Errorf("%s: dangerous rm", c.name)
		}
		if IsSessionPausedMenu(c.screen) || IsAutoModeOffer(c.screen) || IsFeedbackSurvey(c.screen) {
			t.Errorf("%s: other dialog", c.name)
		}
	}
	if !IsHeldMessagePrompt(heldMessage2287) {
		t.Error("held message fixture should be held")
	}
	if IsHeldMessagePrompt(permission2287BashWithHeldQueued) {
		t.Error("排在 Bash 框後面的 held message 還沒開")
	}
	if !strings.Contains(permission2287BashQueueFirst, "\n touch q1.txt\n") || !strings.Contains(permission2287BashQueueSecond, "\n touch q2.txt\n") {
		t.Error("queue fixtures should carry their commands")
	}
	quoted := "● 剛才停在：\n────────────────\n Held message from another session\n ❯ Deny — drop it and tell the sender it was declined\n   Deliver this message to Claude\n" + idleClaude
	if IsHeldMessagePrompt(quoted) {
		t.Error("quoted held message over idle composer is not held")
	}
	if _, ok := PermissionPrompt(quoted); ok {
		t.Error("quoted held message is not a permission prompt")
	}
	if AwaitsMenuChoice(quoted) {
		t.Error("quoted held message is not awaiting a choice")
	}
	noCursor := strings.ReplaceAll(heldMessage2287, " ❯ Deny", "   Deny")
	if IsHeldMessagePrompt(noCursor) {
		t.Error("held message without cursor is not held")
	}
	below := heldMessage2287 + "\n● 繼續做事\n"
	if IsHeldMessagePrompt(below) {
		t.Error("held message with later reply below is not held")
	}
}

func TestAToolUsePromptNamesItsTool(t *testing.T) {
	if got := toolUseName([]string{" demo — Echo Tool: (MCP)", "╌╌╌╌", " text: \"hello\"", "╌╌╌╌"}); got != "MCP" {
		t.Errorf("MCP = %q", got)
	}
	if got := toolUseName([]string{" │ Claude wants to search the web for: x", "╌╌╌╌", " Web Search(\"x\")", "╌╌╌╌"}); got != "Web Search" {
		t.Errorf("web search = %q", got)
	}
	if got := toolUseName([]string{" 說明", "╌╌╌╌", " 沒有括號的內容", "╌╌╌╌"}); got != "Tool use" {
		t.Errorf("no paren = %q", got)
	}
	if got := toolUseName(nil); got != "Tool use" {
		t.Errorf("empty = %q", got)
	}
}

func TestPermissionPromptIgnoresToolUsePayloadRules(t *testing.T) {
	payloadRule := strings.ReplaceAll(permission2287Mcp, " text: \"hello\"\n", " text: \"hello\"\n ────────────\n fake payload heading\n")
	if got, ok := PermissionPrompt(payloadRule); !ok || got != "MCP" {
		t.Errorf("工具輸入內文不能改寫權限框類型：%q, %v", got, ok)
	}
}

func TestPermissionPromptKeepsTallFrameTitle(t *testing.T) {
	var rows []string
	for i := 0; i < 22; i++ {
		rows = append(rows, " wrapped detail row "+strconv.Itoa(i))
	}
	needle := "e/o1.txt)\n╌╌"
	if !strings.Contains(permission2287Read1Of3, needle) {
		t.Fatal("needle missing")
	}
	replacement := "e/o1.txt)\n" + strings.Join(rows, "\n") + "\n╌╌"
	tall := strings.ReplaceAll(permission2287Read1Of3, needle, replacement)
	if got, ok := PermissionPrompt(tall); !ok || got != "Read" {
		t.Errorf("標題雖在末 30 行以外仍在可見畫面內：%q, %v", got, ok)
	}
}

func TestHeldMessagePayloadCannotShadowItsOuterTitle(t *testing.T) {
	payloadTitle := strings.ReplaceAll(heldMessage2287,
		" │ Fixture capture test for issue #775: please just reply ok and do nothing",
		" │ Held message from another session")
	if !IsHeldMessagePrompt(payloadTitle) {
		t.Error("payload 裡重複的標題列不該使真框消失")
	}
	if got, ok := PermissionPrompt(payloadTitle); !ok || got != "Held message" {
		t.Errorf("PermissionPrompt = %q, %v", got, ok)
	}
}

func TestHeldMessage2332RealScreenIsRecognized(t *testing.T) {
	if !IsHeldMessagePrompt(heldMessage2332) {
		t.Error("2.1.332 真畫面：Deny 游標在上、底下只有 ctrl+x a 提示")
	}
	if got, ok := PermissionPrompt(heldMessage2332); !ok || got != "Held message" {
		t.Errorf("PermissionPrompt = %q, %v", got, ok)
	}
	if !AwaitsMenuChoice(heldMessage2332) {
		t.Error("2.1.332 held message should await a choice")
	}
	if !IsHeldMessagePrompt(heldMessage2332DeliverCursor) {
		t.Error("游標在 Deliver 上仍算開著")
	}
	twoCursors := strings.ReplaceAll(heldMessage2332, "   Deliver this message", " ❯ Deliver this message")
	if IsHeldMessagePrompt(twoCursors) {
		t.Error("兩個游標＝畫面讀壞，不判")
	}
	noCursor := strings.ReplaceAll(heldMessage2332, " ❯ Deny", "   Deny")
	if IsHeldMessagePrompt(noCursor) {
		t.Error("沒有游標不判")
	}
	if !IsHeldMessagePrompt(heldMessage2287) {
		t.Error("2.1.287 原樣照認")
	}
}

func TestHeldMessagePromptKeepsItsTitleInATallVisibleFrame(t *testing.T) {
	var rows []string
	for i := 0; i < 22; i++ {
		rows = append(rows, " │ long message detail "+strconv.Itoa(i))
	}
	needle := " │ …[1 line, 80 chars total — full body will be delivered on approve]\n"
	if !strings.Contains(heldMessage2287, needle) {
		t.Fatal("needle missing")
	}
	tall := strings.ReplaceAll(heldMessage2287, needle, needle+strings.Join(rows, "\n")+"\n")
	if !IsHeldMessagePrompt(tall) {
		t.Error("長訊息對話框的標題仍在 80 行可見 pane 內")
	}
}

func TestTheGrok1046TrustDialogIsStillRecognised(t *testing.T) {
	if !IsGrokTrustDialog(grok1046Trust) {
		t.Error("grok 1.0.46 trust dialog should be recognised")
	}
}

func TestOtherScreensAreNotADangerousRmPrompt(t *testing.T) {
	if _, ok := DangerousRmPrompt(""); ok {
		t.Error("empty screen")
	}
	if _, ok := DangerousRmPrompt(permission); ok {
		t.Error("permission")
	}
	if _, ok := DangerousRmPrompt(switchModel); ok {
		t.Error("switch model")
	}
	if _, ok := DangerousRmPrompt(autoMode); ok {
		t.Error("auto mode")
	}
	quoted := "⏺ m12 那顆停在：\n  Dangerous rm operation on statically-unresolvable target: /x/*\n  Do you want to proceed?\n  1. Yes\n  2. No\n" + idleClaude
	if _, ok := DangerousRmPrompt(quoted); ok {
		t.Error("引文，底下是空的輸入列")
	}
	if IsSwitchModelDialog(dangerousRm) || IsAutoModeOffer(dangerousRm) || IsFeedbackSurvey(dangerousRm) {
		t.Error("dangerous rm is not another dialog")
	}
}

func TestTheSessionPausedMenuIsRecognised(t *testing.T) {
	if !IsSessionPausedMenu(sessionPaused) {
		t.Error("session paused menu should be recognised")
	}
	if !AwaitsMenuChoice(sessionPaused) {
		t.Error("session paused menu should await a choice")
	}
	withStatus := sessionPaused + "  cf-ox-fork-fork | agents-manager | Opus 5.5 H 41% | 5h:80%\n"
	if !IsSessionPausedMenu(withStatus) {
		t.Error("status line below should not hide the menu")
	}
	wrapped := strings.Replace(sessionPaused, "for the fixture.\n", "for the fixture.\n  second line\n  third line\n", -1)
	if !IsSessionPausedMenu(wrapped) {
		t.Error("wrapped explanation should still be the menu")
	}
	if IsSessionPausedMenu(permission) || !AwaitsMenuChoice(permission) {
		t.Error("permission menu is not session paused but awaits a choice")
	}
	if IsSessionPausedMenu(dangerousRm) || !AwaitsMenuChoice(dangerousRm) {
		t.Error("dangerous rm is not session paused but awaits a choice")
	}
}

func TestAQuotedOrAnsweredSessionPausedMenuIsNotOpen(t *testing.T) {
	quoted := "⏺ 剛剛停在這個選單：\n  Session paused\n  Details: `[x]`\n  ❯ 1. Switch to Opus 4.8\n    2. Edit prompt and retry\n✻ Cooked for 3s\n" + idleClaude
	if IsSessionPausedMenu(quoted) || AwaitsMenuChoice(quoted) {
		t.Error("引文，底下是空的輸入列")
	}
	running := strings.Replace(sessionPaused, "✻ Waiting", "⏺ Bash(ls)\n  ⎿  ok\n✻ Waiting", -1)
	if IsSessionPausedMenu(running) || AwaitsMenuChoice(running) {
		t.Error("tool running under the menu means it is not open")
	}
	noCursor := strings.Replace(sessionPaused, "❯ 1.", "  1.", -1)
	if IsSessionPausedMenu(noCursor) || AwaitsMenuChoice(noCursor) {
		t.Error("no cursor means not open")
	}
	two := strings.Replace(sessionPaused, "    2. Edit", "  ❯ 2. Edit", -1)
	if AwaitsMenuChoice(two) {
		t.Error("two cursors means not open")
	}
	apart := strings.Replace(sessionPaused, "  This request", "⏺ something else\n  This request", -1)
	if IsSessionPausedMenu(apart) {
		t.Error("separated title is not the menu")
	}
	list := "⏺ 兩個做法：\n  1. 改 daemon\n  2. 改 web\n" + idleClaude
	if AwaitsMenuChoice(list) {
		t.Error("回覆裡的編號清單")
	}
	if AwaitsMenuChoice(dangerousRmAutoDenied) || AwaitsMenuChoice(idleClaude) {
		t.Error("auto denied and idle are not menus")
	}
}

func TestSurveyIsRecognisedEvenWhenWrapped(t *testing.T) {
	if !IsFeedbackSurvey(survey) {
		t.Error("survey should be recognised")
	}
	if !IsFeedbackSurvey(surveyWrapped) {
		t.Error("wrapped survey should be recognised")
	}
}

func TestTheReal2281SurveyIsRecognised(t *testing.T) {
	if !IsFeedbackSurvey(feedbackSurvey) {
		t.Error("real 2.1.281 survey should be recognised")
	}
}

func TestAReplyThatQuotesTheSurveyIsNotTheSurvey(t *testing.T) {
	if IsFeedbackSurvey(feedbackSurveyQuoted) {
		t.Error("底下隔著回合結束那一行＝引文")
	}
	prose := " ⏺ The popup asked How is Claude doing this session? with 1: Bad 2: Fine 3: Good 0: Dismiss and I chose 0.\n ⎿  done\n   ✽ Working…\n"
	if IsFeedbackSurvey(prose) {
		t.Error("選項夾在句子裡不是選項列")
	}
}

func TestAZeroTypedIntoTheComposerIsNotASurvey(t *testing.T) {
	typed := strings.Replace(feedbackSurvey, "\n❯\n", "\n❯ 0\n", 1)
	if typed == feedbackSurvey {
		t.Fatal("前提：fixture 裡有空的輸入列")
	}
	if IsFeedbackSurvey(typed) {
		t.Error("typed zero should end the survey as a prompt")
	}
}

func TestAnEmptyComposerFurtherUpTheScrollbackDoesNotHideALiveSurvey(t *testing.T) {
	scrollback := idleClaude + "\n" + strings.Repeat("⏺ 上一輪做完了。\n", 20)
	if !IsFeedbackSurvey(scrollback + survey) {
		t.Error("問卷在最底下就是問卷，上面有過空輸入列不算")
	}
}

func TestTheSurveyIsRecognisedWithoutRelyingOnTheAssistantBullet(t *testing.T) {
	noBullet := " How is Claude doing this session? (optional)\n   1: Bad    2: Fine   3: Good   0: Dismiss\n > │\n"
	if !IsFeedbackSurvey(noBullet) {
		t.Error("survey without bullet should be recognised")
	}
}

func TestOtherDialogsAreLeftAlone(t *testing.T) {
	if IsFeedbackSurvey(permission) {
		t.Error("permission")
	}
	if IsFeedbackSurvey("") {
		t.Error("empty")
	}
	if IsFeedbackSurvey("Press 0 to dismiss this notice") {
		t.Error("prose")
	}
}

func TestOtherScreensAreNotTheSwitchModelDialog(t *testing.T) {
	if IsSwitchModelDialog(survey) || IsSwitchModelDialog(permission) || IsSwitchModelDialog("") {
		t.Error("other screens are not the switch model dialog")
	}
}

func TestAnswerableScreenWithAToolRunningHasNothingToAnswer(t *testing.T) {
	if ScreenHasAnswerablePrompt(toolRunning) {
		t.Error("running tool call with JSON output has nothing to answer")
	}
}

func TestOrdinaryIdleAndWorkingScreensHaveNothingToAnswer(t *testing.T) {
	for _, c := range []struct{ name, file string }{
		{"claude idle", "testdata/claude-2.1.287-linux-idle.txt"},
		{"claude finished", "testdata/claude-2.1.287-linux-finished.txt"},
		{"dangerous rm 自動拒絕後", "testdata/claude-2.1.281-dangerous-rm-auto-denied.txt"},
		{"feedback survey 被引用", "testdata/claude-2.1.281-feedback-survey-quoted.txt"},
		{"codex working", "testdata/codex-0.155-working.txt"},
		{"codex idle", "testdata/codex-0.160-idle.txt"},
	} {
		if ScreenHasAnswerablePrompt(mustFixture(c.file)) {
			t.Errorf("%s has something to answer", c.name)
		}
	}
}

func TestQuotedPromptWordsAboveAnEmptyComposerAreNotAPrompt(t *testing.T) {
	screen := "⏺ 報告\n  Do you want to proceed? (y/n)\n  1. foo\n  2. bar\n  Enter to select · Esc to cancel\n\n──────────\n❯\n──────────\n  status\n"
	if ScreenHasAnswerablePrompt(screen) {
		t.Error("tool output quoting a prompt above an empty composer is not a prompt")
	}
}

func TestClaudeConfirmationMenusAndQuestionnairesHaveSomethingToAnswer(t *testing.T) {
	for _, c := range []struct{ name, file string }{
		{"bash 權限框", "testdata/claude-2.1.287-bash-permission.txt"},
		{"fetch 權限框", "testdata/claude-2.1.287-fetch-permission.txt"},
		{"Dangerous rm 確認框", "testdata/claude-2.1.281-dangerous-rm.txt"},
		{"Dangerous rm 單列", "testdata/claude-2.1.286-dangerous-rm-one-row.txt"},
		{"AskUserQuestion 單選", "testdata/claude-2.1.290-askuserquestion-radio.txt"},
		{"AskUserQuestion 多選", "testdata/claude-2.1.281-askuserquestion-multiselect.txt"},
		{"滿意度問卷", "testdata/claude-2.1.281-feedback-survey.txt"},
		{"Session paused", "testdata/claude-2.1.281-session-paused.txt"},
		{"onboarding 主題", "testdata/claude-2.1.278-onboarding-theme.txt"},
	} {
		if !ScreenHasAnswerablePrompt(mustFixture(c.file)) {
			t.Errorf("%s should have something to answer", c.name)
		}
	}
}

func TestCodexApprovalsAndDialogsHaveSomethingToAnswer(t *testing.T) {
	for _, c := range []struct{ name, file string }{
		{"codex approve 指令", "testdata/codex-approval-command.txt"},
		{"codex y/N 問句", "testdata/codex-yn-approval-narrow.txt"},
		{"codex 模型遷移", "testdata/codex-0.157-model-migration.txt"},
		{"codex 額度換模型", "testdata/codex-0.157-rate-limit-switch.txt"},
		{"codex 更新選單", "testdata/codex-0.155-update-menu.txt"},
	} {
		if !ScreenHasAnswerablePrompt(mustFixture(c.file)) {
			t.Errorf("%s should have something to answer", c.name)
		}
	}
}

func TestAScreenThatCouldNotBeReadKeepsBlocked(t *testing.T) {
	if !ScreenHasAnswerablePrompt("") {
		t.Error("empty screen keeps blocked")
	}
	if !ScreenHasAnswerablePrompt("   \n\n") {
		t.Error("blank screen keeps blocked")
	}
}

func TestACursorNumberedMenuCountsEvenWithAnEmptyComposerLineElsewhere(t *testing.T) {
	if !ScreenHasAnswerablePrompt("設定\n❯ 1. 繼續\n  2. 取消\n") {
		t.Error("cursor numbered menu should count")
	}
	if !ScreenHasAnswerablePrompt("Proceed?\n[y/n]\n") {
		t.Error("y/n question should count")
	}
}

func TestAgyStepListWithNumbersAndTimerIsNotAnAnswerableMenu(t *testing.T) {
	screen := "  Antigravity CLI 1.5.16\n2/3 steps · 0 failed\n  1. Read the spec\n> 2. Run the tests\n  3. [ ] Update docs\n⋮ 1 more\nRunning command... 18s\n" +
		"────────────────────────────────────────────────────────\n>\n────────────────────────────────────────────────────────\n" +
		"? for shortcuts                                              Gemini 3.8 Flash · high\n"
	if AwaitsMenuChoice(screen) {
		t.Error("步驟清單不是編號選單")
	}
	if ScreenHasAnswerablePrompt(screen) {
		t.Error("空輸入列＋進度列不是要人作答的畫面")
	}
}

func TestQuotedSurveyTextIsNotASurvey(t *testing.T) {
	source := "\npub fn is_feedback_survey(screen: &str) -> bool {\n    let t = flatten(screen);\n    t.contains(\"how is claude doing\") && t.contains(\"dismiss\")\n}\n"
	if IsFeedbackSurvey(source) {
		t.Error("quoted source is not a survey")
	}
	if IsFeedbackSurvey("The transcript quoted how is claude doing and the dismiss option.") {
		t.Error("prose is not a survey")
	}
}

func TestQuotedDangerousRmDialogIsNotApprovable(t *testing.T) {
	rule := strings.Repeat("─", 96)
	for _, name := range []string{"testdata/claude-2.1.358-dangerous-rm.txt", "testdata/claude-2.1.337-dangerous-rm.txt"} {
		dialog := mustFixture(name)
		for label, screen := range map[string]string{
			"idle composer below": dialog + "\n● The dialog is quoted above.\n" + rule + "\n❯\n" + rule + "\n",
			"reply below":         dialog + "\n● The dialog is quoted above.\n",
		} {
			if rm, ok := DangerousRmPrompt(screen); ok && rm.YesNoOnYes {
				t.Errorf("%s, %s: quoted dialog text reads as a dialog waiting on Yes", name, label)
			}
		}
	}
}

func TestDangerousRmCursorAndOptions(t *testing.T) {
	new337 := mustFixture("testdata/claude-2.1.337-dangerous-rm.txt")
	new358 := mustFixture("testdata/claude-2.1.358-dangerous-rm.txt")
	const footer358Text = "tab to amend · ctrl+x r to report unwanted prompt · esc to cancel"
	footer358 := func(suffix string) string {
		out := strings.Replace(new358, footer358Text+"\n", footer358Text+suffix+"\n", 1)
		if out == new358 {
			t.Fatal("the 2.1.358 footer is not on the fixture")
		}
		return out
	}
	if rm, ok := DangerousRmPrompt(new358); !ok || rm.Target != "command substitution output" || rm.Command != "rm -rf $(echo /tmp/claude-1000/s/879570080358/scratchpad/rmcap/work/zz-none)/*" || rm.CommandTruncated {
		t.Fatalf("2.1.358 capture = %+v ok=%v", rm, ok)
	}
	for name, c := range map[string]struct {
		screen string
		onYes  bool
		rows   int
	}{
		"2.1.337":       {new337, true, 1},
		"2.1.281":       {dangerousRm, true, 4},
		"one row":       {dangerousRmOneRow, true, 2},
		"cursor on No":  {strings.Replace(new337, " ❯ 1. Yes\n   2. No\n", "   1. Yes\n ❯ 2. No\n", 1), false, 1},
		"no cursor":     {strings.Replace(new337, " ❯ 1. Yes\n", "   1. Yes\n", 1), false, 1},
		"three options": {strings.Replace(new337, "   2. No\n", "   2. No\n   3. No, and tell Claude what to do\n", 1), false, 1},
		"longer Yes":    {strings.Replace(new337, "1. Yes\n", "1. Yes, and don't ask again\n", 1), false, 1},
		"two rows":      {strings.Replace(new337, ")/*\n╌", ")/*\n more\n╌", 1), true, 2},
		"no footer":     {strings.Replace(new337, " Esc to cancel · Tab to amend · ctrl+x r to report unwanted prompt\n", "", 1), false, 1},
		"2.1.358":       {new358, true, 1},
		"2.1.358 on No": {strings.Replace(new358, " ❯ 1. Yes\n   2. No\n", "   1. Yes\n ❯ 2. No\n", 1), false, 1},
		"footer extra":  {footer358(" · shift+tab to cycle"), false, 1},
		"footer prefix": {footer358("x"), false, 1},
		"footer short":  {strings.Replace(new358, " · ctrl+x r to report unwanted prompt", "", 1), false, 1},
		"footer swap":   {strings.Replace(new358, footer358Text, "esc to cancel · tab to amend · ctrl+x r to report unwanted prompt", 1), false, 1},
		"footer case":   {strings.Replace(new358, footer358Text, "Tab to amend · ctrl+x r to report unwanted prompt · Esc to cancel", 1), false, 1},
		"old + extra":   {strings.Replace(new337, "report unwanted prompt\n", "report unwanted prompt · more\n", 1), false, 1},
		"old 281 extra": {strings.Replace(dangerousRm, "Esc to cancel · Tab to amend\n", "Esc to cancel · Tab to amend to cancel\n", 1), false, 4},
		"draft below":   {new337 + "\n" + strings.Repeat("─", 96) + "\n❯ also delete the logs\n" + strings.Repeat("─", 96) + "\n", false, 1},
		"spinner below": {new337 + "\n✻ Cogitating… (12s · esc to interrupt)\n", false, 1},
		"dialog below":  {new337 + "\n Approve subagent plan?\n ❯ Yes, and switch to default\n   No\n Use arrow keys to navigate · Enter to select\n", false, 1},
	} {
		rm, ok := DangerousRmPrompt(c.screen)
		if !ok {
			t.Errorf("%s: not recognised", name)
			continue
		}
		if rm.YesNoOnYes != c.onYes || rm.CommandRows != c.rows {
			t.Errorf("%s: onYes = %v rows = %d, want %v %d (command %q)", name, rm.YesNoOnYes, rm.CommandRows, c.onYes, c.rows, rm.Command)
		}
	}
}
