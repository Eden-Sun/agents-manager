package main

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/poller"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports/portstest"
)

const l1Prompt = "Reply with PONG please"

const l1Seed = "INSERT INTO turns (id, conversation_id, run_id, origin, status, delivery, auto_resend, created_at) VALUES ('tl','c','r','web','in_flight','ok',1,'2026-12-12T00:00:00.000Z');\n" +
	"INSERT INTO messages (id, conversation_id, turn_id, role, content, source, created_at) VALUES ('ml','c','tl','user','" + l1Prompt + "','web','2026-12-12T00:00:00.000Z');\n"

type l1Pane struct {
	*portstest.FakeHerdrPort
	mu         sync.Mutex
	composer   string
	transcript []string
	typed      []string
	sent       []string
	hideEcho   bool
}

func (p *l1Pane) screen(pane string, source ports.PaneReadSource) ports.HerdrPaneRead {
	p.mu.Lock()
	defer p.mu.Unlock()
	var b strings.Builder
	for _, l := range p.transcript {
		b.WriteString("❯ " + l + "\n")
	}
	b.WriteString(l3Rule + "\n❯ " + p.composer + "\n" + l3Rule + "\n  user. | proj | OP5 61% | 5h:53%(rst 2h 35m) | 7d:95%\n")
	return ports.HerdrPaneRead{PaneID: pane, Source: string(source), Format: "ansi", Text: b.String()}
}

func (p *l1Pane) PaneRead(_ context.Context, _ ports.HostFence, _ ports.SessionID, pane string, source ports.PaneReadSource, _ uint32) (ports.HerdrPaneRead, error) {
	return p.screen(pane, source), nil
}

func (p *l1Pane) PaneReadANSI(_ context.Context, _ ports.HostFence, _ ports.SessionID, pane string, source ports.PaneReadSource, _ uint32) (ports.HerdrPaneRead, error) {
	return p.screen(pane, source), nil
}

func (p *l1Pane) PaneSize(context.Context, ports.HostFence, ports.SessionID, string) (ports.HerdrLayoutPane, bool, error) {
	return ports.HerdrLayoutPane{Cols: 120, Rows: 40}, true, nil
}

func (p *l1Pane) PaneWaitForOutput(_ context.Context, _ ports.HostFence, _ ports.SessionID, pane string, source ports.PaneReadSource, _ uint32, needle string, _ time.Duration) (bool, error) {
	return needle != "" && strings.Contains(p.screen(pane, source).Text, needle), nil
}

func (p *l1Pane) PaneSendText(_ context.Context, _ ports.HostFence, _ ports.SessionID, _, text string) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.composer += text
	p.typed = append(p.typed, text)
	return nil
}

func (p *l1Pane) PaneSendKeys(_ context.Context, _ ports.HostFence, _ ports.SessionID, _ string, keys []string) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if !l1HasEnter(keys) || p.composer == "" {
		return nil
	}
	p.sent = append(p.sent, p.composer)
	if !p.hideEcho {
		p.transcript = append(p.transcript, p.composer)
	}
	p.composer = ""
	return nil
}

func l1HasEnter(keys []string) bool {
	for _, k := range keys {
		if strings.EqualFold(k, "enter") {
			return true
		}
	}
	return false
}

func (p *l1Pane) edit(fn func(*l1Pane)) {
	p.mu.Lock()
	defer p.mu.Unlock()
	fn(p)
}

func (p *l1Pane) snapshot() (typed, sent []string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]string(nil), p.typed...), append([]string(nil), p.sent...)
}

type l1Reader struct{ pane *l1Pane }

func (l1Reader) PortMode() ports.Mode { return ports.ModeReplay }

func (r l1Reader) ReadRunPane(_ context.Context, _ ports.BotID, _ *ports.SessionID, pane string, source ports.PaneReadSource, _ uint32) (*string, error) {
	text := r.pane.screen(pane, source).Text
	return &text, nil
}

func (r l1Reader) ReadStyledRunPane(ctx context.Context, bot ports.BotID, session *ports.SessionID, pane string, source ports.PaneReadSource, lines uint32) (*string, error) {
	return r.ReadRunPane(ctx, bot, session, pane, source, lines)
}

func l1Attach(c *core) *l1Pane {
	log := portstest.NewCallLog()
	pane := &l1Pane{FakeHerdrPort: portstest.NewFakeHerdrPort(log)}
	hosts := portstest.NewFakeHostRuntime(log)
	fence := ports.HostFence{HostID: "local", Generation: 1}
	hosts.SetFence("local", fence)
	hosts.SetConnected(fence, "test", true)
	c.rt.HerdrPort, c.rt.HostRuntime = pane, hosts
	c.rt.RunPaneReader, c.rt.StyledPaneReader = l1Reader{pane}, l1Reader{pane}
	return pane
}

type l1Instant struct {
	ports.Clock
	onSleep func(time.Duration)
}

func (c l1Instant) Sleep(ctx context.Context, d time.Duration) error {
	if c.onSleep != nil {
		c.onSleep(d)
	}
	return ctx.Err()
}

func l1Core(t *testing.T, mode ports.Mode, onSleep func(time.Duration)) (*core, *l1Pane) {
	t.Helper()
	c := shadowCore(t, nil)
	l3Exec(t, c, l3Seed+l1Seed)
	pane := l1Attach(c)
	c.rt.Mode = mode
	real := c.rt.Clock
	c.rt.Clock = l1Instant{Clock: real, onSleep: onSleep}
	c.wirePollStall(poller.StoreState{Store: c.store})
	c.rt.Clock = real
	return c, pane
}

func l1WatchEnded(c *core) bool {
	_, running := c.state.StallTimers.Current("r")
	return !running
}

func l1Turns(t *testing.T, c *core) []string {
	t.Helper()
	return l3Rows(t, c, "SELECT id||' '||status||' '||delivery FROM turns ORDER BY id")
}

func l1Run(c *core) {
	c.lcPoll.stall.ArmStall(context.Background(), "r", "b", "tl")
}

func TestL1ResendThatShowsNoEchoTypesOnceAndLeavesTheTurnUnknown(t *testing.T) {
	c, pane := l1Core(t, ports.ModeLive, nil)
	pane.edit(func(p *l1Pane) { p.hideEcho = true })
	l1Run(c)
	l3Until(t, "the stall watch to end", func() bool { return l1WatchEnded(c) })
	typed, sent := pane.snapshot()
	wantL3(t, "typed", typed, l1Prompt)
	wantL3(t, "sent", sent, l1Prompt)
	wantL3(t, "turns", l1Turns(t, c), "tl in_flight unknown")
}

func TestL1ResendArmsOneLateProofForThisRunBotAndTurn(t *testing.T) {
	c, pane := l1Core(t, ports.ModeLive, nil)
	pane.edit(func(p *l1Pane) { p.hideEcho = true })
	l1Run(c)
	l3Until(t, "the stall watch to end", func() bool { return l1WatchEnded(c) })
	wantL3(t, "late proofs", l3Rows(t, c, "SELECT run_id||' '||turn_id||' '||pane FROM late_proof_pending"), "r tl %1")
	if n := c.lcTurn.lateProof.PendingCount(); n != 0 {
		t.Fatalf("pending in memory = %d, want 0: the late proof is owned by its watcher", n)
	}
}

func TestL1LateEchoPromotesTheUnknownResendWithoutTypingAgain(t *testing.T) {
	c, pane := l1Core(t, ports.ModeLive, nil)
	pane.edit(func(p *l1Pane) { p.hideEcho = true })
	l1Run(c)
	l3Until(t, "the stall watch to end", func() bool { return l1WatchEnded(c) })
	pane.edit(func(p *l1Pane) { p.transcript = append(p.transcript, l1Prompt) })
	l3Until(t, "the late echo promotes the turn to ok", func() bool { return l1Turns(t, c)[0] == "tl in_flight ok" })
	typed, sent := pane.snapshot()
	wantL3(t, "typed", typed, l1Prompt)
	wantL3(t, "sent", sent, l1Prompt)
}

func TestL1ResendInReplayModeTypesNothingAndFailsTheTurnWithTheReason(t *testing.T) {
	c, pane := l1Core(t, ports.ModeReplay, nil)
	pane.edit(func(p *l1Pane) { p.hideEcho = true })
	l1Run(c)
	l3Until(t, "the stall watch to end", func() bool { return l1WatchEnded(c) })
	typed, sent := pane.snapshot()
	wantL3(t, "typed", typed)
	wantL3(t, "sent", sent)
	wantL3(t, "turns", l1Turns(t, c), "tl failed ok")
	msg := l3Rows(t, c, "SELECT content FROM messages WHERE turn_id='tl' AND role='system'")
	if len(msg) != 1 || !strings.Contains(msg[0], "typing_not_allowed") {
		t.Fatalf("system message = %q, want the typing_not_allowed reason", msg)
	}
}
