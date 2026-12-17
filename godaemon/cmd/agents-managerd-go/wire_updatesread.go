package main

import (
	"context"
	"errors"
	"log/slog"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/api/aiapi"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/api/updatesread"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/changelog"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/eventbus"
)

type updatesWiring struct {
	changelog *changelog.Service
}

func wireUpdatesRead(c *core) error {
	service, err := changelog.New(c.lifetime(), c.outbound.http, c.rt.Clock, c.installedVersion, c.rt.LocalFS, c.rt.BgTasks, c.rt.RuntimeMeta.DataDir())
	if err != nil {
		return err
	}
	c.updates.changelog = service
	c.events.in.ChangelogDetected = aiapi.KickDetected
	c.events.in.CodexChangelog = func(ctx context.Context) (string, error) { return service.Fetch(ctx, "codex") }
	updatesread.Configure(updatesread.Runtime{
		Changelog: func() (func(ctx context.Context, host, kind, from, to string) changelog.Reply, bool) {
			return service.Lookup, c.events.in.HostFence != nil && c.events.in.Hosts != nil
		},
		Upstream: func() (map[string]any, bool) {
			if c.events.runtime == nil {
				return nil, false
			}
			return c.events.runtime.upstream.Items(), true
		},
	})
	c.onShutdown = append(c.onShutdown, updatesread.Reset)
	c.loops = append(c.loops, loop{name: "upstream-refresh", restartable: true, run: c.refreshUpstreamOnKindPrefs})
	return nil
}

func (c *core) refreshUpstreamOnKindPrefs(ctx context.Context) {
	rx := c.bus.Subscribe()
	defer rx.Close()
	for {
		event, err := rx.Recv(ctx)
		var lagged *eventbus.LaggedError
		switch {
		case errors.As(err, &lagged):
			slog.Warn("upstream-refresh 漏接事件，直接重算一次", "missed", lagged.Missed)
		case err != nil:
			return
		case event.Kind != eventbus.KindKindPrefsChanged:
			continue
		}
		if c.events.runtime != nil {
			c.events.runtime.upstream.RefreshNow(ctx)
		}
	}
}
