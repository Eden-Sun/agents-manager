package delivery

import (
	"context"
	"strings"
	"testing"
)

func TestCodexCompletionOpenMatchesFootersAndDescribedPrefixCommands(t *testing.T) {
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

func TestCodexCompletionOpenRejectsEveryNearMiss(t *testing.T) {
	const box = "› /fa\n  GPT-6.2-Sol default · /tmp/am-codex-popup\n"
	filler := func(n int) string { return strings.Repeat("  item\n", n) }
	for name, c := range map[string]struct {
		screen string
		want   bool
	}{
		"enter insert footer without esc close":   {"no matches\n\n  enter insert\n\n" + codexCompletionDraftScreen, false},
		"esc close without the enter insert lead": {"no matches\n\n  press esc close\n\n" + codexCompletionDraftScreen, false},
		"enter insert with an App row":            {"› Mail  [App] read mail\n↓\n  enter insert · esc close\n\n" + codexCompletionDraftScreen, true},
		"enter insert with a Plugin row":          {"› Lint  [Plugin] lint it\n↓\n  enter insert · esc close\n\n" + codexCompletionDraftScreen, true},
		"enter insert looks only two rows up":     {"no matches\n  b\n  a\n  enter insert · esc close\n\n" + codexCompletionDraftScreen, false},
		"enter insert sees the second row":        {"no matches\n  a\n  enter insert · esc close\n\n" + codexCompletionDraftScreen, true},
		"enter/tab with up-down select alone":     {"  path\n\n  enter/tab insert · esc close · ↑/↓ select\n\n" + codexCompletionDraftScreen, true},
		"enter/tab with Mentions alone":           {"  Mentions\n  path\n\n  enter/tab insert · esc close\n\n" + codexCompletionDraftScreen, true},
		"enter/tab with no matches alone":         {"  no matches\n  path\n\n  enter/tab insert · esc close\n\n" + codexCompletionDraftScreen, true},
		"enter/tab with neither":                  {"  path\n\n  enter/tab insert · esc close\n\n" + codexCompletionDraftScreen, false},
		"enter/tab sees the sixteenth row":        {"  Mentions\n" + filler(15) + "  enter/tab insert · esc close\n\n" + codexCompletionDraftScreen, true},
		"enter/tab stops after sixteen rows":      {"  Mentions\n" + filler(16) + "  enter/tab insert · esc close\n\n" + codexCompletionDraftScreen, false},
		"a typed prefix with a space":             {"› /fa st  2x speed\n› /fa st\n  GPT-6.2-Sol default · /tmp/am-codex-popup\n", false},
		"an option whose description is blank":    {"› /fast    \n" + box, false},
		"a plain slash row is skipped":            {"› /fast  2x speed\n  /fame  other\n" + box, true},
		"a non-option row ends the scan":          {"› /fast  2x speed\n  fame\n" + box, false},
		"enter/tab footer without esc close":      {"  Mentions\n\n  enter/tab insert · ↑/↓ select\n\n" + codexCompletionDraftScreen, false},
		"a box that is not a slash command":       {"› /›  desc\n›\n  GPT-6.2-Sol default · /tmp/am-codex-popup\n", false},
		"ansi is stripped from the whole screen":  {"no matches\x1b\n  enter insert · esc close\n\n" + codexCompletionDraftScreen, false},
	} {
		if got := CodexCompletionOpen(c.screen); got != c.want {
			t.Errorf("%s: got %v", name, got)
		}
	}
}

func TestComposerStillHoldsOurFoldedPaste(t *testing.T) {
	sent := strings.Repeat("長", 1200)
	screen := "› [Pasted Content 1200 chars]\n\n  GPT-6.2-Sol default · /tmp/am-codex-popup\n"
	if !ComposerStillHolds("codex", screen, sent) {
		t.Fatal("codex folded our paste into a chip of the same length")
	}
	if ComposerStillHolds("codex", strings.Replace(screen, "1200", "1199", 1), sent) {
		t.Fatal("a chip of another length is someone else's paste")
	}
}

func TestMayPressRetrySubmitNeedsAllFourConditions(t *testing.T) {
	if !mayPress("codex", codexCompletionDraftScreen, codexCompletionDraft, false, false) {
		t.Fatal("baseline: our draft still in the box, no evidence, not pressed again")
	}
	if mayPress("codex", codexCompletionDraftScreen, codexCompletionDraft, false, true) {
		t.Fatal("already pressed Enter again: never a second Enter")
	}
	if mayPress("codex", codexCompletionDraftScreen, codexCompletionDraft, true, false) {
		t.Fatal("positive evidence the prompt went: no Enter")
	}
	claudeBox := "────────\n❯ 清過的字\n────────\n"
	if !mayPress("claude", claudeBox+"  ? for shortcuts\n", "清過的字", false, false) {
		t.Fatal("claude baseline")
	}
	if mayPress("claude", claudeBox+"  Removed 1 invisible character · review and press Enter to send\n", "清過的字", false, false) {
		t.Fatal("the invisible-character review notice is the user's call")
	}
	menu := "no matches\n\n  enter insert · esc close\n\n" + codexCompletionDraftScreen
	if !mayPress("codex", menu, codexCompletionDraft, false, false) {
		t.Fatal("the retry submit may look at a menu screen")
	}
	edited := strings.Replace(codexCompletionDraftScreen, "$AM_OUTBOX", "$OTHER", 1)
	if mayPress("codex", edited, codexCompletionDraft, false, false) {
		t.Fatal("a box holding a different draft is not ours to send")
	}
}

type countingTypist struct {
	*fakeTypist
	reads int
}

func (c *countingTypist) ReadStyled(ctx context.Context, pane, source string, lines uint32) (string, error) {
	c.reads++
	return c.fakeTypist.ReadStyled(ctx, pane, source, lines)
}

func TestServicesDismissCodexCompletionSendsNoEscapeIntoAPromptDialog(t *testing.T) {
	screen := rustFixture(t, "codex-0.171.0-workspace-approval.txt") + "\nno matches\n\n  enter insert · esc close\n\n" + codexCompletionDraftScreen
	if !codexDialogOpen(screen) || !CodexCompletionOpen(screen) || !ComposerStillHolds("codex", screen, codexCompletionDraft) {
		t.Fatal("fixture: the menu is open over our draft while the approval dialog is also on screen")
	}
	p := &countingTypist{fakeTypist: &fakeTypist{}}
	ok, err := sendServices(&fakeLate{}).DismissCodexCompletion(context.Background(), p, "pane", "codex", screen, codexCompletionDraft)
	if ok || err != nil {
		t.Fatalf("Escape is the approval dialog's \"No\": %v %v", ok, err)
	}
	if len(p.keys) != 0 || p.reads != 0 {
		t.Fatalf("no key and no reread: %v %d", p.keys, p.reads)
	}
}
