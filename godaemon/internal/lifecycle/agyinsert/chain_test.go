package agyinsert

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	deliv "github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/delivery"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports/portstest"
)

const (
	chainShortcuts = "Keyboard shortcuts\n/ commands\nKeyboard: esc close\n"
	chainSurvey    = " How's the CLI experience so far? Help us improve:\n [1] Good  [2] Fine  [3] Bad  [0] Skip\n? for shortcuts      Gemini 4 Neon · high\n"
)

type chainPane struct {
	screen     string
	texts      []string
	keys       []string
	afterTyped func(p *chainPane)
}

func (p *chainPane) ReadStyled(context.Context, string, string, uint32) (string, error) {
	return p.screen, nil
}
func (p *chainPane) PaneSize(context.Context, string) (uint32, bool, error) { return 120, true, nil }
func (p *chainPane) AgentSessionBound(context.Context, string) bool         { return false }
func (p *chainPane) SendText(_ context.Context, _, text string) error {
	p.texts = append(p.texts, text)
	p.screen = agyRule + "\n> " + text + "\n" + agyRule + "\n"
	if p.afterTyped != nil {
		p.afterTyped(p)
	}
	return nil
}
func (p *chainPane) SendKeys(_ context.Context, _ string, keys []string) error {
	p.keys = append(p.keys, keys...)
	if keys[0] == "Enter" {
		p.screen = restBox
	}
	return nil
}
func (p *chainPane) WaitForOutput(context.Context, string, string, uint32, string, time.Duration) (bool, error) {
	return false, nil
}
func (p *chainPane) ViewportRows(context.Context, string) (*uint32, error) { return nil, nil }
func (p *chainPane) Prompt(context.Context, string, string, time.Duration) error {
	return nil
}
func (p *chainPane) Current(context.Context) bool { return true }

type chainAgy struct{}

func (chainAgy) BlockingDialog(string) (string, bool) { return "", false }

type chainHost struct {
	*fakeHost
	pane         *chainPane
	s            deliv.Services
	beforeTyping func()
}

func (h *chainHost) DeliverQueued(ctx context.Context, _ Pane, run db.Run, bot db.Bot, text string) (deliv.Delivered, error) {
	h.fakeHost.typed = append(h.fakeHost.typed, text)
	if h.beforeTyping != nil {
		h.beforeTyping()
	}
	ready := deliv.Ready{Kind: deliv.PlanType, Pane: "pane-a", Proof: deliv.Proof{Kind: deliv.ProofUnverified}, Submit: deliv.SubmitEnter}
	return h.s.TypePrepared(ctx, h.pane, run, bot, text, ready)
}

func newChain(t *testing.T) (*ifx, *chainHost) {
	t.Helper()
	f := newIfx(t, "")
	h := &chainHost{fakeHost: f.host, pane: &chainPane{screen: restBox}}
	f.in.d.Host = h
	h.s = deliv.Services{Clock: autoClock{portstest.NewFakeClock(0)}, AgyScreen: chainAgy{}, AgyInsert: f.in, AgyState: f.in}
	return f, h
}

func (f *ifx) queuedStill() bool {
	return f.count("SELECT COUNT(*) FROM turns WHERE id='q1' AND status='queued'") == 1
}

func TestAnInsertSendsNoKeyWhenHerdrSaysThePaneIsBusyThoughTheDbSaysIdle(t *testing.T) {
	f, h := newChain(t)
	h.beforeTyping = func() { f.host.idle = false }
	f.insert()
	eq(t, f.queuedStill(), true, "still queued")
	eq(t, len(h.pane.texts), 0, "nothing typed")
	eq(t, len(h.pane.keys), 0, "no key")
}

func TestAnInsertSendsNoKeyWhenAToolStartsAfterTheFirstCheck(t *testing.T) {
	f, h := newChain(t)
	h.beforeTyping = func() {
		at := time.UnixMilli(reportedAt + 10).UTC().Format(time.RFC3339Nano)
		f.exec("INSERT INTO hook_events (id, bot_id, provider, source, body_json, received_at) VALUES ('h','b','agy','http',?, 't')",
			`{"received_at":"`+at+`","payload":{"hookEventName":"PreToolUse","conversationId":"conv-1"}}`)
	}
	f.insert()
	eq(t, f.queuedStill(), true, "still queued")
	eq(t, len(h.pane.texts), 0, "nothing typed")
	eq(t, len(h.pane.keys), 0, "no key")
}

func TestAnInsertSendsNoKeyWhenTheTranscriptGrowsAfterTheFirstCheck(t *testing.T) {
	f, h := newChain(t)
	h.beforeTyping = func() { f.host.lastWrite = reportedAt + 1 }
	f.insert()
	eq(t, f.queuedStill(), true, "still queued")
	eq(t, len(h.pane.texts), 0, "nothing typed")
	eq(t, len(h.pane.keys), 0, "no key")
}

func TestASurveyOrShortcutsScreenIsNeverDismissedWithAKeyWhileInserting(t *testing.T) {
	for _, screen := range []string{chainShortcuts, chainSurvey} {
		f, h := newChain(t)
		h.beforeTyping = func() { h.pane.screen = screen }
		f.insert()
		eq(t, f.queuedStill(), true, "still queued")
		eq(t, len(h.pane.keys), 0, "no esc or 0 for the user")
		eq(t, len(h.pane.texts), 0, "nothing typed")
	}
}

func TestASurveyThatAppearsOnlyAfterThePasteGetsNoKeyAndNoRetype(t *testing.T) {
	f, h := newChain(t)
	h.pane.afterTyped = func(p *chainPane) { p.screen = chainSurvey }
	f.insert()
	eq(t, len(h.pane.keys), 0, "no 0 or backspace after the paste")
	eq(t, strings.Join(h.pane.texts, ""), "cancel the timer", "typed once")
	eq(t, f.queuedStill(), false, "already typed, not left queued")
	eq(t, f.count("SELECT COUNT(*) FROM codex_steers WHERE client_request_id='crid' AND delivery='unknown'"), 1, "recorded unknown")
}

func TestAQuietInsertIsTypedAndSubmittedThroughTheRealDelivery(t *testing.T) {
	f, h := newChain(t)
	f.insert()
	eq(t, strings.Join(h.pane.texts, ""), "cancel the timer", "typed")
	eq(t, strings.Join(h.pane.keys, ","), "Enter", "submitted")
	eq(t, f.in.IsInserting("r"), false, "flag cleared")
}

func eq[T comparable](t *testing.T, got, want T, msg string) {
	t.Helper()
	if got != want {
		t.Fatalf("%s: got %v, want %v", msg, got, want)
	}
}
