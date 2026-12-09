package claude

import (
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/claudemode"
)

func TestClaudeParserAReplyRowWithADotAndTheWordLeftIsNotChrome(t *testing.T) {
	if IsNoise("還剩 · 3 tasks left") {
		t.Error("IsNoise(還剩 · 3 tasks left) = true")
	}
	if IsNoise("Time left · about 5 minutes") {
		t.Error("IsNoise(Time left · about 5 minutes) = true")
	}
	screen := "❯ 進度？\n⏺ 目前狀況：\n  build done · 3 tasks left\n  下一步跑測試\n"
	got, ok := NewParser().ExtractReply(screen)
	if !ok {
		t.Fatalf("ExtractReply: no reply for %q", screen)
	}
	if !strings.Contains(got, "3 tasks left") {
		t.Errorf("回覆中間那行不能被剝掉：%s", got)
	}
	if !IsNoise("gpt-5.6-sol high · ~/p · Context 3% used · 5h 82% left · weekly 97% left") {
		t.Error("codex statusline row not noise")
	}
	if !IsNoise("· 5h 82% left · weekly 97% left") {
		t.Error("codex quota row not noise")
	}
}

func TestClaudeParserALeftFormQuotaStatusRowIsChromeAndNotReply(t *testing.T) {
	row := "hunta | i875-throwaway | SON5.5 H ctx 4% | 5h left 96%(rst 1h 53m) | 7d left 46%(rst 3d 5h) | F5 left 95%"
	if !isStatusChrome(row) {
		t.Errorf("isStatusChrome(%q) = false", row)
	}
	if isStatusChrome("回覆：5h left 96% 是剩餘額度") {
		t.Error("沒有 ` | ` 的回覆行不是狀態列")
	}
	rule := strings.Repeat("─", 60)
	screen := "❯ 額度？\n\n● PONG\n\n✻ Cogitated for 1s · done\n" + rule + "\n❯ \n" + rule + "\n" + row + "\n  ⏵⏵ bypass permissions on (shift+tab to cycle)\n"
	got, ok := NewParser().ExtractReply(screen)
	if !ok || got != "PONG" {
		t.Errorf("ExtractReply = %q, %v; want \"PONG\", true", got, ok)
	}
}

func TestClaudeParserIsNoiseRecognisesTheFiveHLeftStatusline(t *testing.T) {
	for _, row := range []string{
		"hunta | pt | SON5.5 H ctx 4% | 5h left 96%(rst 1h 53m) | 7d left 46%(rst 3d 5h) | F5 left 95%",
		"hunta | pt | SON5.5 H | 5h:96% | 7d:46%",
	} {
		if !IsNoise(row) {
			t.Errorf("IsNoise(%q) = false", row)
		}
	}
	if IsNoise("額度還有 5h left 96%，7d left 46%") {
		t.Error("回覆裡提到 5h left 的句子不是雜訊")
	}
}

func TestClaudeParserEveryPermissionModeRowIsChromeButAPausedReplyRowIsNot(t *testing.T) {
	for _, row := range []string{
		"⏸ manual mode on · ← for agents",
		"⏸ manual mode on · ? for shortcuts",
		"⏸ plan mode on (shift+tab to cycle) · ← for agents",
		"⏵⏵ accept edits on (shift+tab to cycle) · ← for agents",
		"⏵⏵ bypass permissions on (shift+tab to cycle)",
	} {
		if !(isStatusChrome(row) && IsNoise(row)) {
			t.Errorf("mode row %q not chrome/noise", row)
		}
	}
	if claudemode.IsModeRow("⏸ 暫停：等使用者決定 · mode on 的說明") {
		t.Error("暫停中的回覆列不是模式列")
	}
	if IsNoise("⏸ 暫停部署") {
		t.Error("⏸ 暫停部署 是雜訊")
	}
	if IsNoise("⏸ The manual mode on label is confusing here.") {
		t.Error("回覆句子是雜訊")
	}
	if claudemode.IsModeRow("⏸ plan mode on the left is still default") {
		t.Error("句中提到 plan mode on 不是模式列")
	}
	if IsNoise("⏸ plan mode on the left is still default") {
		t.Error("句中提到 plan mode on 被當雜訊")
	}
	quotedStatus := "⏸ Quoted status: plan mode on"
	if claudemode.IsModeRow(quotedStatus) {
		t.Error("句尾引用 mode on 也不是狀態列")
	}
	if IsNoise(quotedStatus) {
		t.Error("句尾引用 mode on 也不能當 chrome 剝除")
	}
	screen := "❯ 狀態？\n⏺ 畫面底下寫著：\n  ⏸ plan mode on the left is still default\n  下一步繼續\n"
	reply, ok := NewParser().ExtractReply(screen)
	if !ok || !strings.Contains(reply, "plan mode on the left is still default") {
		t.Errorf("回覆提到 mode on 不能被剝：%q, %v", reply, ok)
	}
	quotedScreen := "❯ 狀態？\n⏺ 引用了舊狀態列：\n  ⏸ Quoted status: plan mode on\n  下一步繼續\n"
	quotedReply, ok := NewParser().ExtractReply(quotedScreen)
	if !ok || !strings.Contains(quotedReply, quotedStatus) {
		t.Errorf("以 mode on 結尾的引用也不能被剝：%q, %v", quotedReply, ok)
	}
}

func TestClaudeParserTheOneModeRowCheckCoversAllFourModesAndNotAPausedReply(t *testing.T) {
	for _, row := range []string{
		"⏵⏵ bypass permissions on (shift+tab to cycle)",
		"⏵⏵ bypass permissions on (shift+tab to cycle) · ← for agents",
		"⏵⏵ bypass permissions on · 1 shell · ← for agents",
		"  ⏵⏵ bypass permissions on  ",
		"⏵⏵ accept edits on (shift+tab to cycle) · ← for agents",
		"⏵⏵ accept edits on · ? for shortcuts",
		"⏸ plan mode on (shift+tab to cycle) · ← for agents",
		"⏸ plan mode on · ? for shortcuts",
		"⏸ manual mode on · ← for agents",
		"⏸ manual mode on · ? for shortcuts",
		"⏸ manual mode on",
		"bypass permissions on · ← for agents",
		"permissions on (shift+tab to cycle)",
		"(Shift+Tab to cycle) · ← for agents",
	} {
		if !claudemode.IsModeRow(row) {
			t.Errorf("IsModeRow(%q) = false", row)
		}
	}
	for _, reply := range []string{
		"⏸ 暫停：等使用者決定 · mode on 的說明",
		"⏸ 暫停部署",
		"⏸ Paused: waiting for the user · manual mode on is the default",
		"⏸ The manual mode on label is confusing here.",
		"我把 bypass permissions on 這個模式關掉了",
		"manual mode on 是 2.1.288 的預設",
		"",
	} {
		if claudemode.IsModeRow(reply) {
			t.Errorf("IsModeRow(%q) = true", reply)
		}
	}
	fixture := readClaudeFixture(t, "claude-2.1.288-manual-mode-finished.txt")
	lines := rustLines(fixture)
	last := ""
	for i := len(lines) - 1; i >= 0; i-- {
		if strings.TrimSpace(lines[i]) != "" {
			last = lines[i]
			break
		}
	}
	if !claudemode.IsModeRow(last) {
		t.Errorf("fixture last row %q is not a mode row", last)
	}
}

func TestClaudeParserAHintRowUnderALoginErrorIsNotTheActivity(t *testing.T) {
	screen := "❯ go\n  ⎿  Not logged in · Please run /login\n   · Run in another terminal: security unlock-keychain\n"
	if got, ok := NewParser().Activity(screen); ok {
		t.Errorf("Activity = %q, want none", got)
	}
	working := "❯ go\n · Philosophising… (33m 33s · ↓ 94.9k tokens)\n"
	got, ok := NewParser().Activity(working)
	if want := "Philosophising… (33m 33s · ↓ 94.9k tokens)"; !ok || got != want {
		t.Errorf("Activity = %q, %v; want %q", got, ok, want)
	}
}

func TestClaudeParserAReplyRowStartingWithStarOrDotIsNotASpinner(t *testing.T) {
	if IsNoise("* 第一點") {
		t.Error("* 第一點 是雜訊")
	}
	if IsNoise("* Returns the count of items") {
		t.Error("markdown 項目被當雜訊")
	}
	screen := "❯ 寫註解\n⏺ 這樣：\n  /**\n   * Returns the count of items\n   */\n  fn count() {}\n"
	reply, ok := NewParser().ExtractReply(screen)
	if !ok || !strings.Contains(reply, "* Returns the count of items") {
		t.Errorf("程式碼區塊的註解行不能被剝：%q, %v", reply, ok)
	}
	if !IsNoise("* Cooking… (3s · ↓ 1.0k tokens)") {
		t.Error("* Cooking… 活動列應是雜訊")
	}
	if !IsNoise("· Philosophising… (33m 33s · ↓ 94.9k tokens)") {
		t.Error("· Philosophising… 活動列應是雜訊")
	}
	if !IsNoise("✻ Crunched for 9s · done 11:35 PM") {
		t.Error("完成行應是雜訊")
	}
}
