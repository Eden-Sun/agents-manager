package main

import (
	"context"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/hosts"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/hostwire"
)

func TestConnectionChangesReachStateAndSupervisorIndependently(t *testing.T) {
	c := hostsCore(t)
	ctx := context.Background()
	source := apiStateSources{c}
	in := c.events.in
	check := func(label string, main, def bool) {
		t.Helper()
		links, err := c.hostLinks(ctx)
		if err != nil || len(links) == 0 || links[0].Name != hosts.LocalHost || links[0].Connected != main {
			t.Fatalf("%s: supervisor links = %v, %v", label, links, err)
		}
		if source.Connected() != main || c.hosts.sessions.SessionConnected(hosts.LocalHost, hostwire.DefaultSession) != def || c.lcRun.run.DefaultConnected.Get() != def {
			t.Fatalf("%s: state main=%v default=%v", label, source.Connected(), c.lcRun.run.DefaultConnected.Get())
		}
	}
	in.MainConnected(ctx, true)
	in.DefaultConnected(ctx, true)
	check("both connected", true, true)
	in.MainConnected(ctx, false)
	check("main disconnected", false, true)
	in.MainConnected(ctx, true)
	check("main reconnected", true, true)
	in.DefaultConnected(ctx, false)
	check("default disconnected", true, false)
	in.DefaultConnected(ctx, true)
	check("default reconnected", true, true)
}
