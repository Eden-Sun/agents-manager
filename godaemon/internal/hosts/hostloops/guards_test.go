package hostloops

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/hostauth"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/hostexec"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/hosts"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/hosts/mgr"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/tools"
)

func TestAHostWithoutAFenceIsSkippedEverywhere(t *testing.T) {
	t.Parallel()
	e := newEnv("broken", "gone")
	e.hosts.names = []string{"broken"}
	e.hosts.fenceErr["broken"] = true
	e.hosts.connected["broken"] = true
	e.al.cached["broken"] = []tools.Identity{id("cc1")}
	e.al.now["broken"] = []tools.Identity{id("cc2")}
	e.set.pollAliases(context.Background())
	e.set.RefreshVersions(context.Background())
	e.set.detectOnce(context.Background(), "broken")
	e.set.Tighten(context.Background(), "broken")
	if got := e.rec.all(); len(got) != 0 {
		t.Fatalf("no poll, refresh or detect without a fence: %v", got)
	}
	if !slices.Equal(e.set.Owed(), []string{"broken"}) || len(e.exec.runs) != 0 {
		t.Fatal("a fence error is a failed sweep that stays owed, without running anything")
	}
	e.hosts.mu.Lock()
	e.hosts.names = nil
	e.hosts.connected["gone"] = true
	e.hosts.mu.Unlock()
	e.set.Tighten(context.Background(), "gone")
	if len(e.exec.runs) != 0 || slices.Contains(e.set.Owed(), "gone") {
		t.Fatal("a host that is no longer configured is neither swept nor owed")
	}
}

func TestTheSweepUsesTheInstanceRoot(t *testing.T) {
	t.Parallel()
	for _, c := range []struct{ instance, root string }{{"", hosts.RemoteRoot}, {"dev", hosts.RemoteRoot + "/instances/dev"}} {
		e := newEnv("gpu")
		e.set.d.Instance = c.instance
		e.hosts.connected["gpu"] = true
		e.exec.out = func(string) (ports.ExecResult, error) { return ports.ExecResult{Stdout: "AM_TIGHTENED\n"}, nil }
		e.set.Tighten(context.Background(), "gpu")
		if len(e.exec.cmds) != 1 || e.exec.cmds[0] != TightenScript(c.root) {
			t.Fatalf("instance %q: %v", c.instance, e.exec.cmds)
		}
	}
}

func TestAStoppedQueueDropsNewRequests(t *testing.T) {
	t.Parallel()
	e := newEnv("gpu")
	e.start(DetectLoop)()
	e.set.Detect("gpu")
	e.start(PermsLoop)()
	e.set.TightenSoon("gpu")
	if len(e.set.detects.take()) != 0 || len(e.set.tightens.take()) != 0 {
		t.Fatal("requests after the loop stopped are dropped, not queued")
	}
}

func TestIdentitySetsCompareEveryField(t *testing.T) {
	t.Parallel()
	base := tools.Identity{Name: "cc1", Kind: "claude", Host: "gpu", Env: map[string]string{"A": "1"}, Args: []string{"--x"}}
	if !identitiesEqual([]tools.Identity{base}, []tools.Identity{base}) {
		t.Fatal("equal")
	}
	for _, mod := range []func(*tools.Identity){
		func(i *tools.Identity) { i.Name = "cc2" },
		func(i *tools.Identity) { i.Kind = "codex" },
		func(i *tools.Identity) { i.Host = "other" },
		func(i *tools.Identity) { i.Env = map[string]string{"A": "2"} },
		func(i *tools.Identity) { i.Env = map[string]string{"B": "1"} },
		func(i *tools.Identity) { i.Env = map[string]string{"A": "1", "B": "1"} },
		func(i *tools.Identity) { i.Env = nil },
		func(i *tools.Identity) { i.Args = nil },
	} {
		other := base
		other.Env = map[string]string{"A": "1"}
		mod(&other)
		if identitiesEqual([]tools.Identity{base}, []tools.Identity{other}) {
			t.Fatalf("must differ: %+v", other)
		}
	}
	if identitiesEqual([]tools.Identity{base}, nil) {
		t.Fatal("length")
	}
	if got := identityNames([]tools.Identity{base, {Name: "cc2"}}); !slices.Equal(got, []string{"cc1", "cc2"}) || identityNames(nil) == nil {
		t.Fatal(got)
	}
}

func TestZeroOrNegativeIntervalsFallBackToTheDefault(t *testing.T) {
	t.Parallel()
	if or(0, time.Minute) != time.Minute || or(-time.Second, time.Minute) != time.Minute || or(time.Second, time.Minute) != time.Second {
		t.Fatal("or")
	}
}

func TestMgrHostsReadsTheLocalFlagAndTheConnectionStatus(t *testing.T) {
	t.Parallel()
	auth := hostauth.New(t.TempDir(), hostauth.Hooks{})
	m, err := mgr.New(mgr.Config{Auth: auth, Exec: replayExec{hostexec.New(hostexec.Config{LocalGeneration: auth.LocalGeneration(), Resolve: auth.Resolve})}, SSH: hostexec.SSH{}})
	if err != nil {
		t.Fatal(err)
	}
	local := false
	h := MgrHosts{Mgr: m, Auth: auth, Local: func() bool { return local }}
	auth.Apply([]hosts.HostCfg{{Name: "gpu", SSH: "gpu.invalid", SSHPort: 22, HerdrSession: "s"}})
	if h.Connected(hosts.LocalHost) {
		t.Fatal("local follows the herdr flag")
	}
	local = true
	if !h.Connected(hosts.LocalHost) || h.Connected("gpu") || h.Connected("nope") {
		t.Fatal("remote follows mgr status; an unknown host is not connected")
	}
	if !slices.Equal(h.Names(), []string{"gpu", hosts.LocalHost}) {
		t.Fatal(h.Names())
	}
	if f, err := h.Fence(context.Background(), "gpu"); err != nil || f == nil || !strings.EqualFold(f.HostID, "gpu") {
		t.Fatal(f, err)
	}
}

type replayExec struct{ ports.HostExecPort }

func (replayExec) PortMode() ports.Mode { return ports.ModeReplay }

type modeSSH struct {
	ports.SSHPort
	mode ports.Mode
}

func (s modeSSH) PortMode() ports.Mode { return s.mode }

func TestTheVersionPollerHonorsTheManagersReplayMode(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name     string
		ssh      ports.Mode
		mgrExecs func(live *fakeExec, auth *hostauth.Manager) ports.HostExecPort
	}{
		{"ssh replay, exec live", ports.ModeReplay, func(live *fakeExec, _ *hostauth.Manager) ports.HostExecPort { return live }},
		{"ssh live, exec replay", ports.ModeLive, func(_ *fakeExec, auth *hostauth.Manager) ports.HostExecPort {
			return replayExec{hostexec.New(hostexec.Config{LocalGeneration: auth.LocalGeneration(), Resolve: auth.Resolve})}
		}},
	} {
		auth := hostauth.New(t.TempDir(), hostauth.Hooks{})
		live := &fakeExec{}
		m, err := mgr.New(mgr.Config{Auth: auth, Exec: c.mgrExecs(live, auth), SSH: modeSSH{mode: c.ssh}})
		if err != nil {
			t.Fatal(err)
		}
		auth.Apply([]hosts.HostCfg{{Name: "gpu", SSH: "gpu.invalid", SSHPort: 22, HerdrSession: "s"}})
		e := newEnv()
		e.set.d.Hosts = MgrHosts{Mgr: m, Auth: auth, Local: func() bool { return true }}
		e.set.d.Versions = MgrVersions{Mgr: m, Exec: live, Cache: tools.NewCache()}
		e.set.RefreshVersions(context.Background())
		gpu, err := auth.Fence(context.Background(), "gpu")
		if err != nil || gpu == nil {
			t.Fatal(gpu, err)
		}
		live.mu.Lock()
		runs := slices.Clone(live.runs)
		live.mu.Unlock()
		if slices.Contains(runs, gpu.HostID) {
			t.Fatalf("%s: replay must not probe the remote host through a live exec: %v", c.name, runs)
		}
		if len(runs) == 0 {
			t.Fatalf("%s: the local host is still probed", c.name)
		}
	}
}

func TestAReplayExecNeverProbesTheLocalHost(t *testing.T) {
	t.Parallel()
	auth := hostauth.New(t.TempDir(), hostauth.Hooks{})
	inner := &fakeExec{}
	m, err := mgr.New(mgr.Config{Auth: auth, Exec: replayExec{inner}, SSH: modeSSH{mode: ports.ModeReplay}})
	if err != nil {
		t.Fatal(err)
	}
	e := newEnv()
	e.set.d.Hosts = MgrHosts{Mgr: m, Auth: auth, Local: func() bool { return true }}
	e.set.d.Versions = MgrVersions{Mgr: m, Exec: replayExec{inner}, Cache: tools.NewCache()}
	e.set.RefreshVersions(context.Background())
	inner.mu.Lock()
	defer inner.mu.Unlock()
	if len(inner.runs) != 0 {
		t.Fatalf("a replay exec must not run the local herdr probe: %v", inner.runs)
	}
}
