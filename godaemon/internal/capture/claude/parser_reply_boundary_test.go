package claude

import (
	"strings"
	"testing"
)

const claudeBoundaryComposer = "────────────────────────────────\n❯\n────────────────────────────────\n  hunta | survey-cwd | HAI4.5 | 5h:80% | 7d:70%\n  ⏵⏵ bypass permissions on (shift+tab to cycle) · ← for agents\n"

func mustReply(t *testing.T, screen string) string {
	t.Helper()
	got, ok := NewParser().ExtractReply(screen)
	if !ok {
		t.Fatalf("ExtractReply: no reply for %q", screen)
	}
	return got
}

func TestClaudeParserAMarkdownTableAndAHorizontalRuleStayInTheReply(t *testing.T) {
	screen := "❯ 分支狀態？\n⏺ 以下是分支狀態：\n\n  ┌──────────┬────────┐\n  │ 分支     │ 狀態   │\n  │ feat/a   │ 過期   │\n  └──────────┴────────┘\n\n  第一部分：結論\n  ---\n  第二部分：細節很重要\n建議刪掉 feat/a。\n" + claudeBoundaryComposer
	reply := mustReply(t, screen)
	if !strings.Contains(reply, "│ feat/a   │ 過期   │") {
		t.Errorf("表格列被截掉：%s", reply)
	}
	if !strings.Contains(reply, "第二部分：細節很重要") {
		t.Errorf("水平線後面被截掉：%s", reply)
	}
	if !strings.Contains(reply, "建議刪掉 feat/a。") {
		t.Errorf("結論被截掉：%s", reply)
	}
	if strings.Contains(reply, "bypass permissions") {
		t.Errorf("輸入框以下的 chrome 不能進回覆：%s", reply)
	}
	if strings.Contains(reply, "5h:") {
		t.Errorf("狀態列不能進回覆：%s", reply)
	}
}

func TestClaudeParserWarningLinesInsideTheReplyAreKept(t *testing.T) {
	screen := "❯ 可以 force push 嗎？\n⏺ 可以，但注意：\n  ⚠️ 這會刪掉所有未推送的 commit\n  Tip: 先備份\n  ✗ 不要用 --force\n  ✘ 遠端也會被改寫\n  ⏵ 先看 git status\n  其餘沒問題。\n" + claudeBoundaryComposer
	reply := mustReply(t, screen)
	for _, want := range []string{
		"⚠️ 這會刪掉所有未推送的 commit",
		"Tip: 先備份",
		"✗ 不要用 --force",
		"✘ 遠端也會被改寫",
		"⏵ 先看 git status",
		"其餘沒問題。",
	} {
		if !strings.Contains(reply, want) {
			t.Errorf("%q 被截掉：%s", want, reply)
		}
	}
	if strings.Contains(reply, "bypass permissions") {
		t.Errorf("%s", reply)
	}
}

func TestClaudeParserAnOldDotLineAboveAFinishedReplyIsNotBusy(t *testing.T) {
	screen := "❯ 下載？\n⏺ 先前：\n  · 下載中… 還沒好\n  * Loading…\n  已經好了。\n" + claudeBoundaryComposer
	p := NewParser()
	if p.StillBusy(screen) {
		t.Error("舊回覆的項目符號被當成還在跑")
	}
	reply := mustReply(t, screen)
	if !strings.Contains(reply, "· 下載中… 還沒好") {
		t.Errorf("%s", reply)
	}
	if !strings.Contains(reply, "已經好了。") {
		t.Errorf("%s", reply)
	}
	busy := "❯ 下載？\n⏺ 開始了\n· Philosophising… (33m 33s · ↓ 94.9k tokens)\n" + claudeBoundaryComposer
	if !p.StillBusy(busy) {
		t.Error("輸入框正上方的活動列應該算還在跑")
	}
	baking := "❯ Reply with PONG\n✢ Baking… (3s · esc to interrupt)\n──────\n❯\n"
	if !p.StillBusy(baking) {
		t.Error("baking 應該算還在跑")
	}
	if p.StillBusy("• Working (🤖 • esc to interrupt)") {
		t.Error("codex 的 Working 行不能在這裡判忙")
	}
}

func TestClaudeParserTheLastTextBlockWinsOverATrailingToolCall(t *testing.T) {
	screen := "❯ 現在部 demo\n⏺ Bash(herdr agent get cf-1)\n  ⎿  status: working\n\n⏺ 已經交給 memleak 排查，\n  先看這幾點。\n\n⏺ Bash(herdr agent get cf-2 --json)\n  ⎿  {\"status\": \"idle\"}\n     … +3 lines (ctrl+o to expand)\n" + claudeBoundaryComposer
	reply := mustReply(t, screen)
	if want := "已經交給 memleak 排查，\n  先看這幾點。"; reply != want {
		t.Errorf("reply = %q, want %q", reply, want)
	}
}

func TestClaudeParserATextBlockAfterToolCallsIsStillTheReply(t *testing.T) {
	screen := "❯ 看一下\n⏺ Read(src/main.rs)\n  ⎿  Read 120 lines\n\n⏺ Update(src/main.rs)\n  ⎿  Updated\n\n⏺ 改好了，三處。\n" + claudeBoundaryComposer
	if got := mustReply(t, screen); got != "改好了，三處。" {
		t.Errorf("reply = %q", got)
	}
}

func TestClaudeParserATurnWithOnlyToolCallsKeepsTheLastOne(t *testing.T) {
	screen := "❯ 跑\n⏺ Bash(sleep 60)\n  ⎿  Running…\n" + claudeBoundaryComposer
	reply := mustReply(t, screen)
	if !strings.HasPrefix(reply, "Bash(sleep 60)") {
		t.Errorf("reply = %q", reply)
	}
}

func TestClaudeParserAMultilineToolCallAtTheBottomIsStillAToolCall(t *testing.T) {
	screen := "❯ 提交\n⏺ 好，我來提交。\n\n⏺ Bash(SP=/private/tmp/claude-501/x/scratchpad\n      python3 - <<'EOF'…)\n  ⎿  daemon/src/config.rs:262: 內容\n     … +6 lines (ctrl+o to expand)\n" + claudeBoundaryComposer
	if got := mustReply(t, screen); got != "好，我來提交。" {
		t.Errorf("reply = %q", got)
	}
}

func TestClaudeParserARoundedBoxDiagramInTheReplyDoesNotEndIt(t *testing.T) {
	screen := "❯ 畫流程\n⏺ 流程如下：\n\n  ╭────────╮\n  │ 收到請求 │\n  ╰────┬───╯\n       │\n  ╭────▼────╮\n  │ 判斷流程 │\n  ╰─────────╯\n\n圖後文字仍屬於回覆。\n" + claudeBoundaryComposer
	reply := mustReply(t, screen)
	if !strings.Contains(reply, "│ 判斷流程 │") {
		t.Errorf("圖被第一個 ╭ 截掉：%s", reply)
	}
	if !strings.Contains(reply, "圖後文字仍屬於回覆。") {
		t.Errorf("圖後面的文字被截掉：%s", reply)
	}
	if strings.Contains(reply, "bypass permissions") {
		t.Errorf("輸入框以下的 chrome 不能進回覆：%s", reply)
	}
}

func TestClaudeParserAPromptLineQuotedInsideTheReplyIsNotTheEcho(t *testing.T) {
	screen := "❯ 怎麼跑測試\n⏺ 執行：\n  ❯ npm test\n  PASS\n結論：全綠。\n" + claudeBoundaryComposer
	got, ok := NewParser().ExtractReply(screen)
	if want := "執行：\n  ❯ npm test\n  PASS\n結論：全綠。"; !ok || got != want {
		t.Errorf("ExtractReply = %q, %v; want %q", got, ok, want)
	}
	busy := "❯ 跑\n✻ Cooking… (3s · ↓ 1 tokens)\n⏺ 結果：\n  ❯ ls\n"
	if got, ok := NewParser().Activity(busy); !ok || got != "Cooking… (3s · ↓ 1 tokens)" {
		t.Errorf("Activity = %q, %v", got, ok)
	}
}

func TestClaudeParserAComposerRowOfOnlySpacesAfterTheMarkerIsNotTheEcho(t *testing.T) {
	for _, composer := range []string{"❯ ", "❯   ", "❯                                        "} {
		screen := "❯ 問題\n⏺ 答案\n" + composer + "\n"
		if got := mustReply(t, screen); got != "答案" {
			t.Errorf("composer=%q: reply = %q", composer, got)
		}
	}
}

func TestClaudeParserAnIndentedPromptRowNeverCountsAsTheEcho(t *testing.T) {
	screen := "⏺ 舊回覆\n  ❯ 排隊的新問題\n⏺ 新回覆\n" + claudeBoundaryComposer
	if got := mustReply(t, screen); got != "新回覆" {
		t.Errorf("reply = %q", got)
	}
}

func TestClaudeParserAReplyThatMentionsACallIsNotAToolCall(t *testing.T) {
	screen := "❯ 怎麼寫\n⏺ parse(input) 會回傳 Option，\n  記得處理 None。\n" + claudeBoundaryComposer
	reply := mustReply(t, screen)
	if !strings.Contains(reply, "記得處理 None。") {
		t.Errorf("reply = %q", reply)
	}
}
