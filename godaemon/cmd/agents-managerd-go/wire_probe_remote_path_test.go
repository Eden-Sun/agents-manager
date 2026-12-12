package main

import (
	"context"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/hostauth"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/hosts"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports/portstest"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/tools"
)

func probeFixture(t *testing.T, path string) (*hostauth.Manager, ports.HostFence, *portstest.FakeHostExecPort, *portstest.CallLog) {
	t.Helper()
	a := hostauth.New("/fake/home", hostauth.Hooks{})
	a.Apply([]hosts.HostCfg{{Name: "box", SSH: "fake-target", HerdrSession: "fake", RemotePath: path}})
	f, err := a.Fence(context.Background(), "box")
	if err != nil || f == nil {
		t.Fatalf("fence=%v %v", f, err)
	}
	log := portstest.NewCallLog()
	return a, *f, portstest.NewFakeHostExecPort(log), log
}
func probeCommand(t *testing.T, log *portstest.CallLog) string {
	t.Helper()
	for _, c := range log.Snapshot() {
		if c.Port == "host_exec" && c.Method == "exec" {
			return c.Detail["cmd"].(string)
		}
	}
	t.Fatal("no probe executed")
	return ""
}
func assertProbeVariants(t *testing.T, run func(*testing.T, string) string, raw string) {
	t.Helper()
	plain := run(t, "")
	if raw != "" && plain != raw {
		t.Fatalf("unset command=%q want %q", plain, raw)
	}
	prefix := hosts.RemotePathPrefix("/opt/fake tools/bin")
	with := run(t, "/opt/fake tools/bin")
	if with != prefix+plain || strings.Count(with, prefix) != 1 {
		t.Fatalf("configured=%q want=%q", with, prefix+plain)
	}
}
func TestQuotaDetectionIncludesRemotePath(t *testing.T) {
	assertProbeVariants(t, func(t *testing.T, path string) string {
		c := hostsCore(t)
		a, _, exec, log := probeFixture(t, path)
		c.hosts.auth = a
		c.rt.HostExec = exec
		q := quotaRun{c: c}
		if err := q.detect(context.Background(), "box"); err != nil {
			t.Fatal(err)
		}
		return probeCommand(t, log)
	}, tools.ProbeSh)
}
func TestAliasPollIncludesRemotePath(t *testing.T) {
	assertProbeVariants(t, func(t *testing.T, path string) string {
		a, initial, exec, log := probeFixture(t, path)
		ctx := context.Background()
		cache := tools.NewCache()
		if !cache.Publish(ctx, a, "box", tools.HostTools{}, initial) {
			t.Fatal("initial host tools were not published")
		}
		f, err := a.Fence(ctx, "box")
		if err != nil || f == nil {
			t.Fatalf("poll fence: %v %v", f, err)
		}
		exec.SetExecResult(hosts.RemotePathPrefix(path)+tools.AliasSh, ports.ExecResult{Stdout: "AM_ALIAS_END\n"})
		v := hostAliases(exec, a, cache)
		if _, ok := v.Poll(ctx, "box", *f); !ok {
			t.Fatal("poll failed")
		}
		return probeCommand(t, log)
	}, tools.AliasSh)
}
func TestHerdrVersionProbeIncludesRemotePath(t *testing.T) {
	assertProbeVariants(t, func(t *testing.T, path string) string {
		a, f, exec, log := probeFixture(t, path)
		v := hostVersions(exec, a, tools.NewCache(), nil)
		tools.ProbeHerdrCLI(context.Background(), v.Exec, f)
		return probeCommand(t, log)
	}, tools.HerdrCLISh)
}
func TestLoginRecheckIncludesRemotePathAndShadowStaysDenied(t *testing.T) {
	assertProbeVariants(t, func(t *testing.T, path string) string {
		c := hostsCore(t)
		a, f, exec, log := probeFixture(t, path)
		w, ok := c.hosts.recheck.Deps.Exec.(tools.RemotePathExec)
		if !ok || w.HostExecPort != c.deny {
			t.Fatal("shadow recheck must wrap deny port")
		}
		before := c.deny.Calls()
		_, _ = w.Exec(context.Background(), ports.HostFence{HostID: "local"}, "probe", nil)
		if c.deny.Calls() != before+1 {
			t.Fatal("shadow recheck did not refuse exec")
		}
		w.HostExecPort = exec
		w.Resolve = a.Resolve
		r := c.hosts.recheck
		r.Deps.Exec = w
		authority := portstest.NewFakeHostAuthority(nil)
		authority.SetLive("box", f.Generation)
		authority.SetHome("box", "/fake/home")
		r.Deps.Auth = authority
		r.Deps.Config = func(context.Context) []tools.Identity { return []tools.Identity{{Name: "id", Kind: "codex"}} }
		r.Recheck(context.Background(), "box", "id", f)
		return probeCommand(t, log)
	}, "MUSE_NO_AUTO_UPDATE=1 'codex' 'login' 'status' 2>/dev/null </dev/null")
}

func TestProbeRemotePathRejectsStaleHostFence(t *testing.T) {
	a, f, exec, log := probeFixture(t, "/opt/fake/bin")
	a.Reconnect("box")
	w := tools.RemotePathExec{HostExecPort: exec, Resolve: a.Resolve}
	if _, err := w.Exec(context.Background(), f, "probe", nil); err == nil {
		t.Fatal("stale fence accepted")
	}
	if len(log.Snapshot()) != 0 {
		t.Fatal("stale probe reached executor")
	}
}
