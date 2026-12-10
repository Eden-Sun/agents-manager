package prompt

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/capture/claude"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/composer"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/delivery"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/poller"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/screen"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/tuiprompts"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/rewind"
)

const listEcho = "Reply with PONG only"

func rustLines(s string) []string {
	out := strings.Split(s, "\n")
	if len(out) > 0 && out[len(out)-1] == "" {
		out = out[:len(out)-1]
	}
	for i, l := range out {
		out[i] = strings.TrimSuffix(l, "\r")
	}
	return out
}

func plainOf(s string) string {
	lines := rustLines(s)
	for i, l := range lines {
		lines[i] = composer.StripANSI(l)
	}
	return strings.Join(lines, "\n")
}

func withoutList(t *testing.T, s string) string {
	t.Helper()
	lines := rustLines(s)
	text := func(i int) string { return composer.StripANSI(lines[i]) }
	done, box := -1, -1
	for i := range lines {
		if strings.HasPrefix(text(i), "✻") {
			done = i
		}
		if strings.HasPrefix(text(i), "❯") {
			box = i
		}
	}
	if done < 0 || box < 0 {
		t.Fatal("fixture 有回合結束列與輸入框")
	}
	top := box - 1
	if !composer.IsRuleRow(strings.TrimSpace(text(top))) {
		t.Fatal("輸入框上面是框頂")
	}
	out := make([]string, len(lines))
	for i, l := range lines {
		if i > done && i < top {
			l = ""
		}
		out[i] = l
	}
	return strings.Join(out, "\n")
}

func extractedReply(t *testing.T, s string) string {
	t.Helper()
	r, ok, err := screen.ExtractReply("claude", s, claude.NewParser())
	if err != nil {
		t.Fatal(err)
	}
	if !ok {
		return "<none>"
	}
	return r
}

func opt(s string, ok bool) string {
	if !ok {
		return "<none>"
	}
	return s
}

func TestClaude290SuggestionListReadsLikeTheSameScreenWithoutIt(t *testing.T) {
	t.Parallel()
	for _, c := range []struct{ cmd, file string }{
		{"/rewind", "claude-2.1.290-slash-rewind-suggestions.ansi"},
		{"/model", "claude-2.1.290-slash-model-suggestions.ansi"},
		{"/effort", "claude-2.1.290-slash-effort-suggestions.ansi"},
		{"/compact", "claude-2.1.290-slash-compact-suggestions.ansi"},
	} {
		raw := fixture(t, c.file)
		oldStatus := strings.ReplaceAll(plainOf(raw), "5h left 96%", "5h:96%")
		for _, form := range []struct{ name, screen string }{{"ansi", raw}, {"plain", plainOf(raw)}, {"plain-5h", oldStatus}} {
			ctx := c.cmd + " " + form.name
			scr := form.screen
			rows := rustLines(scr)
			for i := range rows {
				rows[i] = composer.StripANSI(rows[i])
			}
			sel := slices.IndexFunc(rows, func(r string) bool { return strings.HasPrefix(r, "  ❯ "+c.cmd+" ") })
			boxed := -1
			for i, r := range rows {
				if strings.TrimRight(r, " \t") == "❯ "+c.cmd {
					boxed = i
				}
			}
			if sel < 0 || boxed < 0 {
				t.Fatalf("%s: 沒有選中列或輸入框 sel=%d box=%d", ctx, sel, boxed)
			}
			eq(t, sel < boxed, true, ctx+": 清單在輸入框上方")
			eq(t, len(strings.TrimRight(rows[sel], " \t")) > len(c.cmd)+10, true, ctx+": 選中列後面有說明欄")

			base := withoutList(t, scr)
			eq(t, strings.Contains(plainOf(base), "  ❯ /"), false, ctx+": 基準畫面沒有清單")
			lines, baseLines := rustLines(scr), rustLines(base)

			eq(t, composer.BoxStateFor("claude", scr), composer.BoxStateFor("claude", base), ctx+": box_state")
			eq(t, composer.BoxStateFor("claude", scr), composer.BoxNonEmpty, ctx+": 框裡有指令")
			eq(t, opt(composer.ComposerText("claude", scr)), opt(composer.ComposerText("claude", base)), ctx+": composer_text")
			eq(t, opt(composer.ComposerText("claude", scr)), c.cmd, ctx+": 框裡就是指令")
			eq(t, opt(composer.ComposerTextWhole("claude", scr)), opt(composer.ComposerTextWhole("claude", base)), ctx+": composer_text_whole")
			eq(t, composer.ComposerTail("claude", lines), composer.ComposerTail("claude", baseLines), ctx+": composer_tail")
			eq(t, composer.PaneAwaitsInput("claude", scr), false, ctx+": 框不空，不是等輸入")
			eq(t, poller.ComposerHoldsPrompt("claude", scr, c.cmd), poller.ComposerHoldsPrompt("claude", base, c.cmd), ctx+": composer_holds_prompt")
			eq(t, opt(composer.PromptSuggestion("claude", scr)), "<none>", ctx+": 清單不是建議下一句")

			eq(t, screen.AfterLastPromptEcho("claude", lines), screen.AfterLastPromptEcho("claude", baseLines), ctx+": 回音索引")
			eq(t, opt(screen.LastPromptEchoText("claude", scr)), opt(screen.LastPromptEchoText("claude", base)), ctx+": 回音文字")
			if form.name == "plain" {
				eq(t, opt(screen.LastPromptEchoText("claude", scr)), listEcho, ctx+": 回音文字")
			}
			eq(t, delivery.EchoRowHits("claude", scr, listEcho), delivery.EchoRowHits("claude", base, listEcho), ctx+": echo_row_hits")
			eq(t, delivery.EchoRowHits("claude", scr, c.cmd), 0, fmt.Sprintf("%s: 選中列不算 `%s` 的回音", ctx, c.cmd))
			eq(t, extractedReply(t, scr), extractedReply(t, base), ctx+": extract_reply")
			if form.name != "ansi" {
				eq(t, extractedReply(t, scr), "PONG", ctx+": 清單不進回覆")
			}

			_, menu := rewind.ParseMenu(scr)
			eq(t, menu, false, ctx+": 不是 rewind 選單")
			eq(t, rewind.InRewindUI(scr), false, ctx+": 不在 rewind 畫面")
			eq(t, tuiprompts.IsSwitchModelDialog(scr), false, ctx+": 不是換模型確認框")
		}
	}
}

func TestIndentedReplyRowsAboveTheBoxAreNotASuggestionList(t *testing.T) {
	t.Parallel()
	rule := strings.Repeat("─", 60)
	scr := "❯ 列出路徑\n\n● 兩個：\n    /etc/hosts  系統檔\n    /tmp/x  暫存\n" + rule + "\n❯ \n" + rule + "\n  hunta | pt | SON5.5 H | 5h:96% | 7d:46%\n  ⏵⏵ bypass permissions on (shift+tab to cycle)\n"
	eq(t, extractedReply(t, scr), "兩個：\n    /etc/hosts  系統檔\n    /tmp/x  暫存")
}
