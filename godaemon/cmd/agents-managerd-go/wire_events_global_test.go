package main

import (
	"context"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/hosts"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/hostwire"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/hookrecv"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/runners/events"
)

func TestTheGlobalSubscriptionDrivesTheSameMainAndDefaultStateAsTheW8Inputs(t *testing.T) {
	c := hostsCore(t)
	ctx := context.Background()
	if c.events.runtime == nil || c.events.runtime.global == nil {
		t.Fatal("the events runtime must be built in the shadow assembly")
	}
	g := c.events.runtime.global
	main := c.events.in.MainSession()
	mainRole := events.RoleFor(events.LocalHost, main, main)
	defaultRole := events.RoleFor(events.LocalHost, hostwire.DefaultSession, main)
	if !mainRole.Main || mainRole.Default || defaultRole.Main || !defaultRole.Default {
		t.Fatalf("roles: main %+v default %+v", mainRole, defaultRole)
	}
	sessions := c.hosts.sessions
	check := func(step string, n int, herdr, def bool) {
		t.Helper()
		got := daemonStatuses(t, c)
		if len(got) != n {
			t.Fatalf("%s: daemon_status count = %d, want %d: %v", step, len(got), n, got)
		}
		if n > 0 {
			last := got[n-1]
			if last["herdr_connected"] != herdr || last["default_connected"] != def {
				t.Fatalf("%s: daemon_status = %v, want herdr %v default %v", step, last, herdr, def)
			}
		}
		if sessions.SessionConnected(hosts.LocalHost, main) != herdr || sessions.SessionConnected(hosts.LocalHost, hostwire.DefaultSession) != def {
			t.Fatalf("%s: session lookups disagree with the subscription state", step)
		}
		if c.lcRun.run.DefaultConnected.Get() != def || c.rt.DaemonConnection.DaemonConnected() != herdr {
			t.Fatalf("%s: W1's default flag or DaemonConnection disagree with the subscription state", step)
		}
	}
	check("start", 0, false, false)
	g.SetConnected(ctx, mainRole, true)
	check("main subscription up", 1, true, false)
	g.SetConnected(ctx, defaultRole, true)
	check("default subscription up", 2, true, true)
	g.SetConnected(ctx, defaultRole, true)
	check("default subscription up again", 2, true, true)
	g.SetConnected(ctx, events.RoleFor("gpu", "am-gpu", main), false)
	check("a remote subscription drops", 2, true, true)
	g.SetConnected(ctx, mainRole, false)
	check("main subscription dropped", 3, false, true)
	g.SetConnected(ctx, defaultRole, false)
	check("default subscription dropped", 4, false, false)
}

type lifetimeLines struct{ got chan context.Context }

func (l *lifetimeLines) ProcessLocked(ctx context.Context, _ ports.BotLockGuard, _ hookrecv.HookBody) error {
	l.got <- ctx
	<-ctx.Done()
	return nil
}

func TestAStatusLineIsProcessedOnTheDaemonLifetime(t *testing.T) {
	c := shadowCore(t, nil)
	rt := c.events.runtime
	if rt == nil {
		t.Fatal("the events runtime must be built in the shadow assembly")
	}
	p := &lifetimeLines{got: make(chan context.Context, 1)}
	rt.statusLines = events.NewStatusLines(c.rt.BotLock, p, c.rt.BgTasks)
	rt.SubmitStatusLine(hookrecv.HookBody{BotID: "b1", Provider: "claude"})
	var task context.Context
	select {
	case task = <-p.got:
	case <-time.After(10 * time.Second):
		t.Fatal("the submitted statusline was never processed")
	}
	if task.Err() != nil {
		t.Fatalf("the statusline must run on the daemon lifetime, its context already ended: %v", task.Err())
	}
	c.shutdown(nil)
	select {
	case <-task.Done():
	case <-time.After(10 * time.Second):
		t.Fatal("the statusline context must end with the daemon lifetime")
	}
}
