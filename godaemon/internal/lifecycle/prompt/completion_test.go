package prompt

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/delivery"
)

const codexCompletionDraft = "這是隔離的測試，請只回覆測試字樣。\n第二行測試派工輸入框。\n第三行應完整保留 $AM_OUTBOX"

const codexCompletionDraftScreen = `› 這是隔離的測試，請只回覆測試字樣。
  第二行測試派工輸入框。
  第三行應完整保留 $AM_OUTBOX

  GPT-6.2-Sol default · /tmp/am-codex-popup
`

type completionPane struct {
	keys    [][]string
	after   string
	sendErr error
	reads   []string
}

func (p *completionPane) SendKeys(_ context.Context, pane string, keys []string) error {
	p.keys = append(p.keys, append([]string{pane}, keys...))
	return p.sendErr
}

func (p *completionPane) ReadStyled(_ context.Context, pane, source string, lines uint32) (string, error) {
	p.reads = append(p.reads, pane+"|"+source+"|"+string(rune('0'+lines/100)))
	return p.after, nil
}

func TestCodexEscapeRequiresBothAClosedMenuAndTheSameDraft(t *testing.T) {
	g := newGuardEnv(t, "codex", "").g
	if !g.CodexDraftReadyAfterEscape(codexCompletionDraftScreen, codexCompletionDraft) {
		t.Fatal("closed menu, same draft")
	}
	menu := "no matches\n\n  enter insert · esc close\n\n" + codexCompletionDraftScreen
	if !delivery.MayPressRetrySubmit("codex", menu, codexCompletionDraft, false, false) {
		t.Fatal("the retry submit may look at a menu screen")
	}
	if g.CodexDraftReadyAfterEscape(menu, codexCompletionDraft) {
		t.Fatal("menu still open")
	}
	if g.CodexDraftReadyAfterEscape("›\n\n  GPT-6.2-Sol default · /tmp/am-codex-popup\n", codexCompletionDraft) {
		t.Fatal("draft gone")
	}
	edited := strings.Replace(codexCompletionDraftScreen, "$AM_OUTBOX", "$OTHER", 1)
	if g.CodexDraftReadyAfterEscape(edited, codexCompletionDraft) {
		t.Fatal("edited draft")
	}
}

func TestDismissCodexCompletionPressesEscapeOnlyOnTheInlineMenu(t *testing.T) {
	ctx := context.Background()
	g := newGuardEnv(t, "codex", "").g
	menu := "no matches\n\n  enter insert · esc close\n\n" + codexCompletionDraftScreen

	p := &completionPane{}
	for _, c := range []struct{ kind, screen string }{{"claude", menu}, {"codex", codexCompletionDraftScreen}} {
		if ok, err := g.DismissCodexCompletion(ctx, p, "pane", c.kind, c.screen, codexCompletionDraft); !ok || err != nil {
			t.Fatalf("%s: nothing to dismiss is ready: %v %v", c.kind, ok, err)
		}
	}
	edited := strings.Replace(menu, "$AM_OUTBOX", "$OTHER", 1)
	if ok, err := g.DismissCodexCompletion(ctx, p, "pane", "codex", edited, codexCompletionDraft); ok || err != nil {
		t.Fatalf("someone else's draft: no key: %v %v", ok, err)
	}
	if len(p.keys) != 0 || len(p.reads) != 0 {
		t.Fatalf("%v %v", p.keys, p.reads)
	}

	p = &completionPane{after: codexCompletionDraftScreen}
	if ok, err := g.DismissCodexCompletion(ctx, p, "pane", "codex", menu, codexCompletionDraft); !ok || err != nil {
		t.Fatalf("%v %v", ok, err)
	}
	if len(p.keys) != 1 || strings.Join(p.keys[0], ",") != "pane,Escape" || len(p.reads) != 1 || p.reads[0] != "pane|"+delivery.ScanSource+"|4" {
		t.Fatalf("one Escape then a fresh composer read: %v %v", p.keys, p.reads)
	}

	p = &completionPane{after: menu}
	if ok, _ := g.DismissCodexCompletion(ctx, p, "pane", "codex", menu, codexCompletionDraft); ok {
		t.Fatal("the menu did not close")
	}
	p = &completionPane{sendErr: errors.New("herdr")}
	if ok, err := g.DismissCodexCompletion(ctx, p, "pane", "codex", menu, codexCompletionDraft); ok || err == nil || len(p.reads) != 0 {
		t.Fatalf("a failed key is an error: %v %v", ok, err)
	}
}

func TestCodexDraftIsNotReadyUnderTheSecurityBanner(t *testing.T) {
	g := newGuardEnv(t, "codex", "").g
	banner := strings.Replace(fixture(t, "codex-0.159.3-security-setup-banner.txt"), "› Ask Codex to do anything\n", strings.SplitN(codexCompletionDraftScreen, "\n\n", 2)[0]+"\n", 1)
	if _, open := g.AgentPromptDialogReason("codex", banner); !open || !delivery.ComposerStillHolds("codex", banner, codexCompletionDraft) {
		t.Fatal("fixture: the banner is up and our draft is still in the box")
	}
	if g.CodexDraftReadyAfterEscape(banner, codexCompletionDraft) {
		t.Fatal("Enter on the security banner would pick its option, not send the draft")
	}
}

func TestDismissCodexCompletionSendsNoEscapeIntoAPromptDialog(t *testing.T) {
	g := newGuardEnv(t, "codex", "").g
	screen := fixture(t, "codex-0.171.0-workspace-approval.txt") + "\nno matches\n\n  enter insert · esc close\n\n" + codexCompletionDraftScreen
	if reason, open := g.AgentPromptDialogReason("codex", screen); !open || reason != "dialog_open" || !delivery.CodexCompletionOpen(screen) || !delivery.ComposerStillHolds("codex", screen, codexCompletionDraft) {
		t.Fatal("fixture: the menu is open over our draft while the approval dialog is also on screen")
	}
	p := &completionPane{after: codexCompletionDraftScreen}
	if ok, err := g.DismissCodexCompletion(context.Background(), p, "pane", "codex", screen, codexCompletionDraft); ok || err != nil {
		t.Fatalf("Escape is the approval dialog's \"No\": %v %v", ok, err)
	}
	if len(p.keys) != 0 || len(p.reads) != 0 {
		t.Fatalf("no key and no reread: %v %v", p.keys, p.reads)
	}
}

func TestDismissCodexCompletionSettlesBeforeRereading(t *testing.T) {
	e := newGuardEnv(t, "codex", "")
	clock := &autoClock{}
	g, err := NewGuards(GuardDeps{Store: e.store, Clock: clock, Hosts: e.hosts, Runs: &fakeRuns{client: e.client}, Resume: e.f, Notes: e.f, DangerousRm: e.f,
		Agy: e.f, Grok: e.f, CwdPrompt: e.f, Codex: e.f, Composer: e.f})
	if err != nil {
		t.Fatal(err)
	}
	menu := "no matches\n\n  enter insert · esc close\n\n" + codexCompletionDraftScreen
	p := &completionPane{after: codexCompletionDraftScreen}
	if ok, err := g.DismissCodexCompletion(context.Background(), p, "pane", "codex", menu, codexCompletionDraft); !ok || err != nil {
		t.Fatalf("%v %v", ok, err)
	}
	if got := time.Duration(clock.now); got != 700*time.Millisecond {
		t.Fatalf("codex needs TYPE_SETTLE_MS to redraw after Escape before the composer is read again: slept %v", got)
	}
}
