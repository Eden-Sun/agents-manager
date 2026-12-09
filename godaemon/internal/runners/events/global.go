package events

import (
	"context"
	"log/slog"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/herdr"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/messages"
)

type Role struct {
	Main    bool
	Default bool
}

func RoleFor(host, session, mainSession string) Role {
	return Role{
		Main:    host == LocalHost && session == mainSession,
		Default: host == LocalHost && session == "default",
	}
}

type GlobalHooks interface {
	SetConnected(ctx context.Context, role Role, up bool)
	Established(ctx context.Context, host, session string, role Role, recover bool)
	Handle(ctx context.Context, host, session string, ev herdr.Event)
}

type GlobalLoop struct {
	Host     string
	Session  string
	Role     Role
	Sessions Sessions
	Hooks    GlobalHooks
}

var globalSubscriptions = []map[string]any{
	{"type": "pane.exited"},
	{"type": "pane.closed"},
	{"type": "workspace.closed"},
	{"type": "pane.agent_detected"},
}

func (g GlobalLoop) Run(ctx context.Context) {
	backoff := messages.HerdrSubscribeInitialBackoff
	reconnectPending := false
	for {
		client, ok := g.Sessions.Client(ctx, g.Host, g.Session)
		if !ok {
			slog.Info("host gone; stopping global subscription", "host", g.Host)
			return
		}
		var connectedFor *time.Duration
		stream, err := client.Subscribe(globalSubscriptions)
		if err == nil {
			g.Hooks.SetConnected(ctx, g.Role, true)
			g.Hooks.Established(ctx, g.Host, g.Session, g.Role, g.Role.Main && reconnectPending)
			if g.Role.Main {
				reconnectPending = false
			}
			slog.Info("global herdr event subscription established", "host", g.Host, "session", g.Session)
			connectedAt := time.Now()
			consume(ctx, stream, func(ev herdr.Event) {
				g.Hooks.Handle(ctx, g.Host, g.Session, ev)
			})
			if ctx.Err() != nil {
				return
			}
			d := time.Since(connectedAt)
			connectedFor = &d
			g.Hooks.SetConnected(ctx, g.Role, false)
			if g.Role.Main {
				reconnectPending = true
			}
			slog.Warn("global herdr event subscription dropped", "host", g.Host, "session", g.Session)
		} else {
			if ctx.Err() != nil {
				return
			}
			g.Hooks.SetConnected(ctx, g.Role, false)
			slog.Debug("herdr subscribe failed", "host", g.Host, "session", g.Session, "error", err)
		}
		if g.Host != LocalHost && !g.Sessions.HostConnected(ctx, g.Host) {
			slog.Info("host disconnected; global subscription yields to the supervisor", "host", g.Host)
			return
		}
		delay := messages.HerdrSubscribeRetryDelay(backoff, connectedFor)
		if !sleep(ctx, delay) {
			return
		}
		backoff = nextBackoff(delay)
	}
}
