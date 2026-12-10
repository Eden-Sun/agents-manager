package delivery

import (
	"strings"
	"testing"
)

const codexCompletionDraft = "這是隔離的測試，請只回覆測試字樣。\n第二行測試派工輸入框。\n第三行應完整保留 $AM_OUTBOX"

const codexCompletionDraftScreen = `› 這是隔離的測試，請只回覆測試字樣。
  第二行測試派工輸入框。
  第三行應完整保留 $AM_OUTBOX

  GPT-6.2-Sol default · /tmp/am-codex-popup
`

func TestCodexCompletionFootersAboveTheCurrentComposerAreDetected(t *testing.T) {
	for _, popup := range []string{
		"no matches\n\n  \x1b[2menter insert · esc close\x1b[0m\n\n",
		"  Mentions\n  path\n  no matches\n\n  enter/tab insert · esc close · ↑/↓ select · ←/→ filter\n\n",
	} {
		if !CodexCompletionOpen(popup + codexCompletionDraftScreen) {
			t.Fatalf("%q", popup)
		}
		history := popup + "› 引用選單的舊問題\n\n• 舊回覆\n\n" + codexCompletionDraftScreen
		if CodexCompletionOpen(history) {
			t.Fatalf("history %q", popup)
		}
	}
	if CodexCompletionOpen(codexCompletionDraftScreen) {
		t.Fatal("plain draft")
	}
	if CodexCompletionOpen("• 可用的快捷鍵如下\n\n  enter insert · esc close\n\n" + codexCompletionDraftScreen) {
		t.Fatal("quoted hint")
	}
	if !CodexCompletionOpen("› Create pet  [Skill] Create pets\n↓\n  enter insert · esc close\n\n" + codexCompletionDraftScreen) {
		t.Fatal("matching skill")
	}
	if !CodexCompletionOpen("› /model  choose what model and reasoning effort to use\n› /mo\n  GPT-6.2-Sol default · /tmp/am-codex-popup\n") {
		t.Fatal("slash prefix")
	}
	if !CodexCompletionOpen("› /model  choose what model and reasoning effort to use\n  /fast  2x speed\n› /\n  GPT-6.2-Sol default · /tmp/am-codex-popup\n") {
		t.Fatal("bare slash")
	}
	if CodexCompletionOpen("  /model  choose what model and reasoning effort to use\n› /這是一般訊息\n  第二行\n  GPT-6.2-Sol default · /tmp/am-codex-popup\n") {
		t.Fatal("prose starting with a slash")
	}
	if CodexCompletionOpen("› /model  choose what model and reasoning effort to use\n› /fa\n  GPT-6.2-Sol default · /tmp/am-codex-popup\n") {
		t.Fatal("the highlighted command must start with what the box typed; /model is not a completion of /fa, so no Escape")
	}
	if !CodexCompletionOpen("› /fast  2x speed\n› /fa\n  GPT-6.2-Sol default · /tmp/am-codex-popup\n") {
		t.Fatal("/fast completes /fa")
	}
	if CodexCompletionOpen("› /model\n› /mo\n  GPT-6.2-Sol default · /tmp/am-codex-popup\n") {
		t.Fatal("a slash row without a description is not a menu option")
	}
}

func TestComposerStillHoldsTheSameDraftOnly(t *testing.T) {
	if !ComposerStillHolds("codex", codexCompletionDraftScreen, codexCompletionDraft) {
		t.Fatal("same draft")
	}
	if ComposerStillHolds("codex", strings.Replace(codexCompletionDraftScreen, "$AM_OUTBOX", "$OTHER", 1), codexCompletionDraft) {
		t.Fatal("edited draft")
	}
	if ComposerStillHolds("codex", "›\n\n  GPT-6.2-Sol default · /tmp/am-codex-popup\n", codexCompletionDraft) {
		t.Fatal("empty box")
	}
}
