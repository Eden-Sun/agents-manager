package limitmenu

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

type Presser struct {
	d       Deps
	mu      sync.Mutex
	pressed map[string]bool
}

func New(d Deps) (*Presser, error) {
	if d.Store == nil || d.Routes == nil || d.Enabled == nil || d.TryBotLock == nil {
		return nil, errors.New("limitmenu: missing dependency")
	}
	return &Presser{d: d, pressed: map[string]bool{}}, nil
}

type target struct {
	run    db.Run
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
	return target{run: *run, pane: *run.PaneID, socket: client.SocketPath(), client: client}, true
}

func (t target) menu(ctx context.Context) (menu tuiprompts.UsageLimitMenu, shown, read bool) {
	r, err := t.client.PaneRead(ctx, t.pane, readVisible, readLines)
	if err != nil || r.PaneID != t.pane || r.Source != readVisible || r.Truncated {
		return menu, false, false
	}
	menu, shown = tuiprompts.ParseUsageLimitMenu(r.Text)
	return menu, shown, true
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
	menu, shown, read := t.menu(ctx)
	if !read {
		return
	}
	if !shown {
		p.forget(run.ID)
		return
	}
	if !menu.OnStopAndWait || p.wasPressed(run.ID) {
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
	if menu, shown, read = again.menu(ctx); !read || !shown || !menu.OnStopAndWait || !p.d.Enabled() || !p.claim(run.ID) {
		return
	}
	if err := again.client.PaneSendKeys(ctx, again.pane, []string{"Enter"}); err != nil {
		slog.Warn("turbo: cannot answer the usage limit menu", "run", run.ID, "bot", run.BotID, "error", err)
		return
	}
	slog.Info("turbo: chose \"Stop and wait for limit to reset\" on the usage limit menu", "run", run.ID, "bot", run.BotID)
}

func (p *Presser) wasPressed(runID string) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.pressed[runID]
}

func (p *Presser) claim(runID string) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.pressed[runID] {
		return false
	}
	p.pressed[runID] = true
	return true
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
