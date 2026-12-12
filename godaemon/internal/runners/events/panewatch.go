package events

import (
	"context"
	"log/slog"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/gosafe"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/herdr"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/messages"
)

type PaneHooks interface {
	Status(ctx context.Context, host, session string, ev herdr.Event)
}

type PaneWatch struct {
	Key      PaneKey
	Sessions Sessions
	Hooks    PaneHooks
}

type paneExit int

const (
	paneCancelled paneExit = iota
	paneHostGone
	paneRunEnded
)

func (r *Registry) WatchPane(parent context.Context, p PaneWatch) {
	key := p.Key
	r.mu.Lock()
	if _, ok := r.watchers[key]; ok {
		r.mu.Unlock()
		return
	}
	t, ctx, ok := r.admitLocked(parent)
	if !ok {
		r.mu.Unlock()
		return
	}
	r.nextGen++
	gen := r.nextGen
	r.gens[key] = gen
	r.watchers[key] = t
	r.mu.Unlock()
	go func() {
		defer gosafe.Recover("events.Registry.WatchPane")
		defer r.finish(t)
		switch p.run(ctx) {
		case paneCancelled:
		case paneRunEnded:
			r.forgetWatcher(key, gen, true)
		case paneHostGone:
			r.forgetWatcher(key, gen, false)
		}
	}()
}

func (p PaneWatch) run(ctx context.Context) paneExit {
	host, session, pane := p.Key.Host, p.Key.Session, p.Key.Pane
	backoff := messages.HerdrSubscribeInitialBackoff
	resubscribing := false
	for {
		client, ok := p.Sessions.Client(ctx, host, session)
		if !ok {
			return paneHostGone
		}
		var connectedFor *time.Duration
		stream, err := client.Subscribe([]map[string]any{{"type": "pane.agent_status_changed", "pane_id": pane}})
		if err == nil {
			slog.Info("watching pane agent status", "host", host, "session", session, "pane_id", pane)
			if resubscribing {
				p.resync(ctx, client)
			}
			resubscribing = true
			connectedAt := time.Now()
			consume(ctx, stream, func(ev herdr.Event) {
				p.Hooks.Status(ctx, host, session, ev)
			})
			if ctx.Err() != nil {
				return paneCancelled
			}
			d := time.Since(connectedAt)
			connectedFor = &d
			slog.Info("pane status subscription dropped", "host", host, "session", session, "pane_id", pane)
		} else {
			if ctx.Err() != nil {
				return paneCancelled
			}
			resubscribing = true
			slog.Debug("pane status subscribe failed", "host", host, "session", session, "pane_id", pane, "error", err)
		}
		fallback, ok := p.Sessions.SessionFor(ctx, host)
		if !ok {
			slog.Warn("watcher cannot tell the host's session; keeping it", "host", host, "pane_id", pane)
		} else {
			runs, err := p.Sessions.ActiveRuns(ctx, host, pane, session, fallback)
			switch {
			case err != nil:
				slog.Warn("watcher cannot read the pane's runs; keeping it", "host", host, "pane_id", pane, "error", err)
			case runs == 0:
				return paneRunEnded
			}
		}
		delay := messages.HerdrSubscribeRetryDelay(backoff, connectedFor)
		if !sleep(ctx, delay) {
			return paneCancelled
		}
		backoff = nextBackoff(delay)
	}
}

func (p PaneWatch) resync(ctx context.Context, client Client) {
	resyncPane(ctx, client, p.Key, p.Hooks)
}
