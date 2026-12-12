package identitylogin

import (
	"context"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports/portstest"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/runners/hostshell"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/runners/loginassist"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/tools"
)

type rvRig struct {
	svc         *Service
	hosts       h12Hosts
	shells      *h12Shells
	recheck     *h12Recheck
	prompts     *h12Prompts
	cache       *tools.Cache
	hostChanged *int
	sleepCalls  *int
	nowCalls    *int
}

func rvNewRig(t *testing.T) *rvRig {
	t.Helper()
	hosts := h12Hosts{FakeHostAuthority: portstest.NewFakeHostAuthority(nil)}
	hosts.SetLive("local", 1)
	hosts.SetLive("m4p", 1)
	hosts.SetHome("local", t.TempDir())
	shells := &h12Shells{}
	assist, err := loginassist.New(loginassist.Deps{
		Shells:  h12AssistShells{},
		Hosts:   h12AssistHosts{},
		Herdr:   h12AssistHerdr{},
		Outcome: h12AssistOutcome{},
		Now:     time.Now,
	})
	if err != nil {
		t.Fatal(err)
	}
	yes := true
	cache := tools.NewCache()
	fence, err := hosts.Fence(context.Background(), ports.HostID("local"))
	if err != nil || fence == nil {
		t.Fatalf("fence: %v", err)
	}
	p := "/usr/local/bin/claude"
	seeded := tools.HostTools{
		Tools: map[string]tools.ToolInfo{"claude": {Installed: true, Path: &p}},
		Identities: map[string]tools.IdentityInfo{
			"cc1": {LoggedIn: &yes},
		},
		CheckedAt: "t",
	}
	if !cache.Publish(context.Background(), hosts.FakeHostAuthority, "local", seeded, *fence) {
		t.Fatal("seed tool cache")
	}
	m4pFence, err := hosts.Fence(context.Background(), ports.HostID("m4p"))
	if err != nil || m4pFence == nil {
		t.Fatalf("fence m4p: %v", err)
	}
	if !cache.Publish(context.Background(), hosts.FakeHostAuthority, "m4p", tools.HostTools{CheckedAt: "t"}, *m4pFence) {
		t.Fatal("seed empty m4p tool cache")
	}
	hostChanged := 0
	sleepCalls := 0
	nowCalls := 0
	rig := &rvRig{
		hosts: hosts, shells: shells, cache: cache,
		recheck: &h12Recheck{}, prompts: &h12Prompts{},
		hostChanged: &hostChanged, sleepCalls: &sleepCalls, nowCalls: &nowCalls,
	}
	svc, err := New(Deps{
		Hosts:   hosts,
		Shells:  shells,
		Clients: h12Clients{},
		Herdr:   h12Herdr{},
		Assist:  h12Assist{real: assist},
		Recheck: rig.recheck,
		Prompts: rig.prompts,
		HostChanged: func(context.Context, ports.HostFence) {
			*rig.hostChanged++
		},
		Detect:   func(string) {},
		Lifetime: context.Background(),
		Now: func() time.Time {
			*rig.nowCalls++
			if *rig.nowCalls <= 1 {
				return time.Unix(1_700_000_000, 0)
			}
			return time.Unix(1_700_000_000, 0).Add(13 * time.Second)
		},
		Sleep: func(context.Context, time.Duration) bool {
			*rig.sleepCalls++
			return *rig.sleepCalls <= 1
		},
		Tools: tools.Deps{
			Exec:  portstest.NewFakeHostExecPort(nil),
			Auth:  hosts.FakeHostAuthority,
			Cache: cache,
			Now:   func() string { return "t-rv" },
			Config: func(context.Context) []tools.Identity {
				return []tools.Identity{{Name: "cc1", Kind: "claude", Env: map[string]string{"CLAUDE_CONFIG_DIR": "~/.claude-cc1"}}}
			},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	rig.svc = svc
	return rig
}

func rvLoggedIn(t *testing.T, rig *rvRig) *bool {
	t.Helper()
	ht, ok := rig.cache.Snapshot("local")
	if !ok {
		t.Fatal("no cached tools for local")
	}
	info, ok := ht.Identities["cc1"]
	if !ok {
		t.Fatal("cc1 missing from cache")
	}
	return info.LoggedIn
}

func rvWatched(fence ports.HostFence, logout bool) watched {
	return watched{
		host: "local", identity: "cc1", kind: "claude", logout: logout,
		fence: fence, shell: hostshell.Shell{PaneID: "pane-1"},
	}
}

func TestRvFinishWithStaleFenceLeavesPaneCacheAndHostChangedAlone(t *testing.T) {
	rig := rvNewRig(t)
	rig.hosts.Retire("local")
	fence := ports.HostFence{HostID: "local", Generation: 1}
	rig.svc.finish(context.Background(), rvWatched(fence, true))

	if _, closes, _ := rig.shells.snapshot(); closes != 0 {
		t.Fatalf("stale finish must not close the pane, closes=%d", closes)
	}
	if got := rvLoggedIn(t, rig); got == nil || !*got {
		t.Fatalf("stale finish must not write the cache, cc1 LoggedIn=%v", got)
	}
	if *rig.hostChanged != 0 {
		t.Fatalf("stale finish must not emit HostChanged, got %d", *rig.hostChanged)
	}
}

func TestRvFinishWithCurrentFenceClosesPaneRecordsLogoutAndEmitsHostChanged(t *testing.T) {
	rig := rvNewRig(t)
	fence := ports.HostFence{HostID: "local", Generation: 1}
	rig.svc.finish(context.Background(), rvWatched(fence, true))

	if _, closes, _ := rig.shells.snapshot(); closes != 1 {
		t.Fatalf("current finish must close the pane once, closes=%d", closes)
	}
	if got := rvLoggedIn(t, rig); got == nil || *got {
		t.Fatalf("current finish must record cc1 logged out, LoggedIn=%v", got)
	}
	if *rig.hostChanged != 1 {
		t.Fatalf("current finish must emit HostChanged once, got %d", *rig.hostChanged)
	}
}

func TestRvWatchWithStaleFenceEndsWithoutRecheckOrFinish(t *testing.T) {
	rig := rvNewRig(t)
	rig.hosts.Retire("local")
	yes := true
	rig.recheck.result = &yes
	fence := ports.HostFence{HostID: "local", Generation: 1}
	rig.svc.watch(rvWatched(fence, false))

	rig.recheck.mu.Lock()
	calls := rig.recheck.calls
	rig.recheck.mu.Unlock()
	if calls != 0 {
		t.Fatalf("stale watch must end before any recheck/finish, calls=%d", calls)
	}
	rig.prompts.mu.Lock()
	pushes := rig.prompts.calls
	rig.prompts.mu.Unlock()
	if pushes != 0 {
		t.Fatalf("stale watch must not push prompts, got %d", pushes)
	}
	if _, closes, _ := rig.shells.snapshot(); closes != 0 {
		t.Fatalf("stale watch must not close the pane, closes=%d", closes)
	}
}
