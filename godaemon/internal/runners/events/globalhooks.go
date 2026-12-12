package events

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/herdr"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

const agentDetectedReconcileDelay = 2 * time.Second

type GlobalDeps struct {
	Close    *CloseHandler
	Sessions Sessions
	Tasks    ports.BgTasks
	Lifetime context.Context

	MainConnected         func(ctx context.Context, up bool)
	DefaultConnected      func(ctx context.Context, up bool)
	SyncDefault           func(ctx context.Context) error
	RefreshHerdrVersion   func(ctx context.Context, host string)
	RecoverAfterReconnect func(ctx context.Context, host, session string)
	ReconcileAndAutostart func(ctx context.Context, host string, autostart bool)
	WantsReconcile        func(ctx context.Context, host, session string, data map[string]any) bool
	RequestImmediatePass  func(host string)
}

type Global struct {
	d     GlobalDeps
	delay time.Duration
	sleep func(context.Context, time.Duration) bool
}

var _ GlobalHooks = (*Global)(nil)

func NewGlobal(d GlobalDeps) (*Global, error) {
	switch {
	case d.Close == nil:
		return nil, errors.New("global hooks: close handler is required")
	case d.Sessions == nil:
		return nil, errors.New("global hooks: sessions are required")
	case d.Tasks == nil:
		return nil, errors.New("global hooks: background tasks are required")
	case d.Lifetime == nil:
		return nil, errors.New("global hooks: the daemon lifetime context is required")
	case d.MainConnected == nil || d.DefaultConnected == nil || d.SyncDefault == nil:
		return nil, errors.New("global hooks: connection and default session hooks are required")
	case d.RefreshHerdrVersion == nil || d.RecoverAfterReconnect == nil:
		return nil, errors.New("global hooks: herdr version refresh and reconnect recovery are required")
	case d.ReconcileAndAutostart == nil || d.WantsReconcile == nil || d.RequestImmediatePass == nil:
		return nil, errors.New("global hooks: reconcile hooks are required")
	}
	return &Global{d: d, delay: agentDetectedReconcileDelay, sleep: sleep}, nil
}

func (g *Global) SetConnected(ctx context.Context, role Role, up bool) {
	if role.Main {
		g.d.MainConnected(ctx, up)
	}
	if role.Default {
		g.d.DefaultConnected(ctx, up)
	}
}

func (g *Global) Established(ctx context.Context, host, session string, role Role, recover bool) {
	if role.Main || host != LocalHost {
		g.d.Tasks.Go(g.d.Lifetime, "herdr-version-refresh", func(task context.Context) {
			g.d.RefreshHerdrVersion(task, host)
		})
	}
	if role.Main && recover {
		g.d.RecoverAfterReconnect(ctx, host, session)
	}
	if role.Default {
		if err := g.d.SyncDefault(ctx); err != nil {
			slog.Debug("default session sync failed", "host", host, "session", session, "error", err)
		}
		return
	}
	g.d.ReconcileAndAutostart(ctx, host, host != LocalHost || role.Main)
}

func (g *Global) Handle(ctx context.Context, host, session string, ev herdr.Event) {
	if messageName(ev) != "pane_agent_detected" {
		g.d.Close.HandleGlobal(g.d.Lifetime, host, session, ev)
		return
	}
	if host == LocalHost && session == "default" {
		if err := g.d.SyncDefault(ctx); err != nil {
			slog.Debug("default session sync after agent detection failed", "host", host, "session", session, "error", err)
		}
		return
	}
	if main, ok := g.d.Sessions.SessionFor(ctx, host); !ok || main != session {
		return
	}
	if !g.d.WantsReconcile(ctx, host, session, decodeData(ev)) {
		return
	}
	g.d.Tasks.Go(g.d.Lifetime, "agent-detected-reconcile", func(task context.Context) {
		if g.sleep(task, g.delay) {
			g.d.RequestImmediatePass(host)
		}
	})
}
