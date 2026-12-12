package main

import (
	"context"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/hosts"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/hosts/mgr"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports/portstest"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/tools"
)

type probeLiveExec struct{ *portstest.FakeHostExecPort }

func (probeLiveExec) PortMode() ports.Mode { return ports.ModeLive }

type probeLiveSSH struct{ ports.SSHPort }

func (probeLiveSSH) PortMode() ports.Mode { return ports.ModeLive }

func TestRecheckUsesTheRuntimeExecutor(t *testing.T) {
	c := shadowCore(t, func(o *options) { o.port = 18731 })
	fake := portstest.NewFakeHostExecPort(portstest.NewCallLog())
	c.rt.HostExec = fake
	if err := wireHosts(c); err != nil {
		t.Fatal(err)
	}
	wrapped, ok := c.hosts.recheck.Deps.Exec.(tools.RemotePathExec)
	if !ok || wrapped.HostExecPort != fake {
		t.Fatalf("recheck executor=%T, underlying=%v", c.hosts.recheck.Deps.Exec, wrapped.HostExecPort)
	}
}

func TestManualHerdrVersionRefreshUsesRemotePath(t *testing.T) {
	c := shadowCore(t, func(o *options) { o.port = 18731 })
	a, f, exec, log := probeFixture(t, "/opt/fake/bin")
	live := probeLiveExec{exec}
	manager, err := mgr.New(mgr.Config{Auth: a, Exec: live, SSH: probeLiveSSH{}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(manager.Shutdown)
	c.hosts.auth = a
	c.hosts.conns.mgr = manager
	c.rt.HostExec = live
	c.refreshHerdrVersion(context.Background(), f.HostID)
	got := probeCommand(t, log)
	want := hosts.RemotePathPrefix("/opt/fake/bin") + tools.HerdrCLISh
	if got != want {
		t.Fatalf("probe=%q want=%q", got, want)
	}
}
