package rmconfirm

import (
	"context"
	"errors"
	"log/slog"
	"sync"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/surveydismiss"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/tuiprompts"
)

const (
	readLines   = 80
	readVisible = "visible"
)

type Deps struct {
	Store      *db.CoreStore
	Routes     surveydismiss.Routes
	Enabled    func() bool
	TryBotLock func(botID string) (unlock func(), ok bool)
}

type press struct {
	command string
	again   bool
}

type Presser struct {
	d       Deps
	mu      sync.Mutex
	pressed map[string]*press
}

func New(d Deps) (*Presser, error) {
	if d.Store == nil || d.Routes == nil || d.Enabled == nil || d.TryBotLock == nil {
		return nil, errors.New("rmconfirm: missing dependency")
	}
	return &Presser{d: d, pressed: map[string]*press{}}, nil
}

type target struct {
	pane   string
	socket string
	client surveydismiss.Client
}

func (p *Presser) current(ctx context.Context, expected db.Run) (target, bool) {
	var bot *db.Bot
	var run *db.Run
	var host string
	if err := p.d.Store.Read(func(q db.CoreConn) (err error) {
		if bot, err = db.Fetch[db.Bot](ctx, q, expected.BotID); err != nil || bot == nil {
			return err
		}
		if run, err = db.ActiveRun(ctx, q, expected.BotID); err != nil || run == nil {
			return err
		}
		host, err = db.BotHost(ctx, q, expected.BotID)
		return err
	}); err != nil || bot == nil || bot.Kind != "claude" || run == nil {
		return target{}, false
	}
	if run.ID != expected.ID || run.State != "running" || run.PaneID == nil {
		return target{}, false
	}
	session, ok := p.d.Routes.SessionForRun(ctx, *run)
	if !ok {
		return target{}, false
	}
	client, ok := p.d.Routes.ClientForSession(ctx, host, session)
	if !ok {
		return target{}, false
	}
	return target{pane: *run.PaneID, socket: client.SocketPath(), client: client}, true
}

func (t target) dialog(ctx context.Context) (rm tuiprompts.DangerousRm, shown, read bool) {
	r, err := t.client.PaneRead(ctx, t.pane, readVisible, readLines)
	if err != nil || r.PaneID != t.pane || r.Source != readVisible || r.Truncated {
		return rm, false, false
	}
	rm, shown = tuiprompts.DangerousRmPrompt(r.Text)
	return rm, shown, true
}

func (p *Presser) Observe(ctx context.Context, run db.Run) {
	if !p.d.Enabled() {
		p.forget(run.ID)
		return
	}
	t, ok := p.current(ctx, run)
	if !ok {
		return
	}
	rm, shown, read := t.dialog(ctx)
	if !read {
		return
	}
	if !shown {
		p.forget(run.ID)
		return
	}
	if p.seenAgain(run.ID, rm.Command) || !Approvable(rm) {
		return
	}
	unlock, ok := p.d.TryBotLock(run.BotID)
	if !ok {
		return
	}
	defer unlock()
	again, ok := p.current(ctx, run)
	if !ok || again.pane != t.pane || again.socket != t.socket {
		return
	}
	now, shown, read := again.dialog(ctx)
	if !read || !shown || now.Command != rm.Command || !Approvable(now) || !p.d.Enabled() || !p.claim(run.ID, now.Command) {
		return
	}
	if err := again.client.PaneSendKeys(ctx, again.pane, []string{"Enter"}); err != nil {
		slog.Warn("dangerous rm: cannot answer the confirmation", "run", run.ID, "bot", run.BotID, "command", now.Command, "error", err)
		p.forget(run.ID)
		return
	}
	slog.Info("dangerous rm: chose \"1. Yes\" on the confirmation (auto-approve is on)", "run", run.ID, "bot", run.BotID, "command", now.Command)
}

func (p *Presser) seenAgain(runID, command string) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	prev := p.pressed[runID]
	if prev == nil || prev.command != command {
		return false
	}
	prev.again = true
	return true
}

func (p *Presser) claim(runID, command string) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	if prev := p.pressed[runID]; prev != nil && prev.command == command {
		return false
	}
	p.pressed[runID] = &press{command: command}
	return true
}

func (p *Presser) Handled(runID, command string) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	prev := p.pressed[runID]
	return prev != nil && prev.command == command && !prev.again
}

func (p *Presser) forget(runID string) {
	p.mu.Lock()
	delete(p.pressed, runID)
	p.mu.Unlock()
}

func (p *Presser) RetainRuns(active []string) {
	keep := make(map[string]bool, len(active))
	for _, id := range active {
		keep[id] = true
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	for id := range p.pressed {
		if !keep[id] {
			delete(p.pressed, id)
		}
	}
}
