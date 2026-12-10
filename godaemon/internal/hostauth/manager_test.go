package hostauth

import (
	"context"
	"errors"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/hosts"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports/portstest"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/tools"
)

func box(ssh string) hosts.HostCfg {
	return hosts.HostCfg{Name: "box", SSH: ssh, SSHPort: 22, HerdrSession: "am"}
}

func capture(t *testing.T, m *Manager, host string) ports.HostFence {
	t.Helper()
	f, err := m.Fence(context.Background(), host)
	if err != nil || f == nil {
		t.Fatalf("fence %s: %v %v", host, f, err)
	}
	return *f
}

func current(t *testing.T, m *Manager, f ports.HostFence) bool {
	t.Helper()
	ok, err := m.IsCurrent(context.Background(), f)
	if err != nil {
		t.Fatal(err)
	}
	return ok
}

func claim(t *testing.T, m *Manager, f ports.HostFence) bool {
	t.Helper()
	ok, err := m.ClaimPublish(context.Background(), f)
	if err != nil {
		t.Fatal(err)
	}
	return ok
}

func TestCurrentFenceTakesNoTicketAndMatchesACapturedFence(t *testing.T) {
	m := New("/home/me", Hooks{})
	first := capture(t, m, hosts.LocalHost)
	seen, err := m.CurrentFence(context.Background(), hosts.LocalHost)
	if err != nil || seen == nil || seen.Ticket != 0 {
		t.Fatalf("current fence: %+v %v", seen, err)
	}
	second := capture(t, m, hosts.LocalHost)
	if first.Ticket != 1 || second.Ticket != 2 {
		t.Fatalf("tickets: %d %d", first.Ticket, second.Ticket)
	}
	if !first.SameAuthority(*seen) || !first.SameAuthority(second) || !current(t, m, first) || !current(t, m, *seen) {
		t.Fatal("tickets must not change the authority")
	}
	if claim(t, m, *seen) {
		t.Fatal("a fence without a ticket must not publish")
	}
	if current(t, m, ports.HostFence{HostID: hosts.LocalHost}) {
		t.Fatal("a zero fence is never current")
	}
	if f, err := m.Fence(context.Background(), "nope"); f != nil || err != nil {
		t.Fatalf("unknown host: %v %v", f, err)
	}
}

func TestPublishOrderIsPerConnectionAndResetsOnReplacement(t *testing.T) {
	var replaced, removed []string
	m := New("/home/me", Hooks{
		Replaced: func(h string) { replaced = append(replaced, h) },
		Removed:  func(h string) { removed = append(removed, h) },
	})
	if got := m.Apply([]hosts.HostCfg{box("a")}); !slices.Equal(got, []string{"box"}) || len(replaced) != 0 {
		t.Fatalf("first apply: %v %v", got, replaced)
	}
	older := capture(t, m, "box")
	newer := capture(t, m, "box")
	if !claim(t, m, newer) || claim(t, m, older) || claim(t, m, newer) {
		t.Fatal("once per ticket, never older")
	}
	if got := m.Apply([]hosts.HostCfg{box("a")}); len(got) != 0 || !current(t, m, newer) {
		t.Fatalf("an unchanged config keeps the connection: %v", got)
	}

	after, ok := m.Reconnect("box")
	if !ok || current(t, m, newer) || after.SameAuthority(newer) {
		t.Fatal("a reconnect supersedes older fences")
	}
	if next := capture(t, m, "box"); next.Ticket != 3 || !claim(t, m, next) {
		t.Fatalf("a reconnect keeps the counters: %+v", next)
	}

	old := capture(t, m, "box")
	m.Apply([]hosts.HostCfg{box("b")})
	if !slices.Equal(replaced, []string{"box"}) || current(t, m, old) {
		t.Fatalf("replacement: %v", replaced)
	}
	fresh := capture(t, m, "box")
	if fresh.Ticket != 1 || claim(t, m, old) || !claim(t, m, fresh) {
		t.Fatalf("a new connection starts its own counters: %+v", fresh)
	}

	m.Apply(nil)
	if !slices.Equal(removed, []string{"box"}) || current(t, m, fresh) {
		t.Fatalf("removal: %v", removed)
	}
	if f, _ := m.CurrentFence(context.Background(), "box"); f != nil {
		t.Fatalf("a removed host has no fence: %+v", f)
	}
	m.Apply([]hosts.HostCfg{box("b")})
	if again := capture(t, m, "box"); current(t, m, fresh) || fresh.SameAuthority(again) {
		t.Fatal("a host added back must not revive old fences")
	}
}

func TestApplyIgnoresLocalAndLocalCannotBeRemoved(t *testing.T) {
	m := New("", Hooks{})
	before := capture(t, m, hosts.LocalHost)
	if got := m.Apply([]hosts.HostCfg{{Name: hosts.LocalHost, SSH: "x"}}); len(got) != 0 {
		t.Fatalf("local row: %v", got)
	}
	if m.Remove(hosts.LocalHost) {
		t.Fatal("local removed")
	}
	if _, ok := m.Reconnect(hosts.LocalHost); !ok || !current(t, m, before) || m.LocalGeneration() != before.Generation {
		t.Fatal("local keeps its generation")
	}
	if home, err := m.Home(context.Background(), before); err != nil || home != "/tmp" {
		t.Fatalf("local home fallback: %q %v", home, err)
	}
}

func TestRemoteHomeIsReadOnceAndNeverBorrowedFromThisMachine(t *testing.T) {
	m := New("/home/me", Hooks{})
	m.Apply([]hosts.HostCfg{box("a")})
	log := portstest.NewCallLog()
	exec := portstest.NewFakeHostExecPort(log)
	m.SetExec(exec)
	f := capture(t, m, "box")

	exec.SetExecResult(homeProbe, ports.ExecResult{ExitCode: 255})
	if home, err := m.Home(context.Background(), f); err == nil || home != "" {
		t.Fatalf("an unreadable remote home is an error: %q %v", home, err)
	}
	if _, ok := m.DaemonURL(context.Background(), f, 7788); ok {
		t.Fatal("no ssh source yet")
	}
	exec.SetExecResult(homeProbe, ports.ExecResult{Stdout: "/Users/r\nAM_SSH_CONNECTION=fd00::1 50000 fd00::2 22\n"})
	for range 2 {
		if home, err := m.Home(context.Background(), f); err != nil || home != "/Users/r" {
			t.Fatalf("remote home: %q %v", home, err)
		}
		exec.SetExecResult(homeProbe, ports.ExecResult{ExitCode: 1})
	}
	if url, ok := m.DaemonURL(context.Background(), f, 7788); !ok || url != "http://[fd00::1]:7788" {
		t.Fatalf("daemon url: %q %v", url, ok)
	}

	m.Apply([]hosts.HostCfg{box("b")})
	if home, err := m.Home(context.Background(), f); err == nil || home != "" {
		t.Fatalf("a replaced connection must not answer: %q %v", home, err)
	}
	if home, err := m.Home(context.Background(), capture(t, m, "box")); err == nil || home != "" {
		t.Fatalf("a replaced connection starts without a cached home: %q %v", home, err)
	}
}

func TestResolveFeedsHostExecTheLiveGeneration(t *testing.T) {
	m := New("/home/me", Hooks{})
	url := "http://override"
	cfg := box("a")
	cfg.DaemonURL, cfg.SSHOpts = &url, []string{"-4"}
	m.Apply([]hosts.HostCfg{cfg})
	cfg.SSHOpts[0] = "-6"
	url = "changed"
	entry, ok := m.Resolve("box")
	if !ok || entry.Generation != capture(t, m, "box").Generation || entry.Cfg.SSHOpts[0] != "-4" || *entry.Cfg.DaemonURL != "http://override" {
		t.Fatalf("resolve: %+v %v", entry, ok)
	}
	if got, ok := m.DaemonURL(context.Background(), capture(t, m, "box"), 1); !ok || got != "http://override" {
		t.Fatalf("override wins: %q %v", got, ok)
	}
	if _, ok := m.Resolve(hosts.LocalHost); ok {
		t.Fatal("local is not an ssh host")
	}
}

func TestToolsCachePublishesWithACapturedFenceInOrder(t *testing.T) {
	m := New("/home/me", Hooks{})
	cache := tools.NewCache()
	publish := func(f ports.HostFence) bool {
		return cache.Publish(context.Background(), m, hosts.LocalHost, tools.HostTools{}, f)
	}
	older := capture(t, m, hosts.LocalHost)
	newer := capture(t, m, hosts.LocalHost)
	if !publish(newer) || publish(older) {
		t.Fatal("the newer observation wins")
	}
	seen, _ := m.CurrentFence(context.Background(), hosts.LocalHost)
	if publish(*seen) {
		t.Fatal("a fence without a ticket must not publish")
	}
	if !publish(capture(t, m, hosts.LocalHost)) {
		t.Fatal("the next observation publishes")
	}
}

func TestRunIfCurrentHoldsTheGateWhileTheCallbackReadsTheManager(t *testing.T) {
	m := New("/home/me", Hooks{})
	m.Apply([]hosts.HostCfg{box("a")})
	f := capture(t, m, "box")
	inside := make(chan struct{})
	release := make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(2)
	applied := make(chan struct{})
	go func() {
		defer wg.Done()
		ran, err := m.RunIfCurrent(context.Background(), f, func(ctx context.Context) error {
			close(inside)
			<-release
			if !ports.HoldsFence(ctx, f) || ports.HoldsFence(context.Background(), f) {
				return errors.New("the callback context must carry the held fence")
			}
			if seen, err := m.CurrentFence(ctx, "box"); err != nil || seen == nil || !seen.SameAuthority(f) {
				return errors.New("authority changed inside the callback")
			}
			if ok, err := m.IsCurrent(ctx, f); err != nil || !ok {
				return errors.New("not current inside the callback")
			}
			return nil
		})
		if !ran || err != nil {
			t.Errorf("run: %v %v", ran, err)
		}
	}()
	<-inside
	go func() {
		defer wg.Done()
		m.Apply([]hosts.HostCfg{box("b")})
		close(applied)
	}()
	select {
	case <-applied:
		t.Fatal("reconfigure must wait for the running operation")
	case <-time.After(50 * time.Millisecond):
	}
	close(release)
	done := make(chan struct{})
	go func() { wg.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("deadlock")
	}
	ran, err := m.RunIfCurrent(context.Background(), f, func(context.Context) error {
		t.Error("ran on a superseded fence")
		return nil
	})
	if ran || err != nil {
		t.Fatalf("superseded: %v %v", ran, err)
	}
}

func TestNamesListsTheLocalHostAndTheLiveConfiguredHostsSorted(t *testing.T) {
	m := New(t.TempDir(), Hooks{})
	m.Apply([]hosts.HostCfg{{Name: "m4p", SSH: "m4p"}, {Name: "bx", SSH: "bx"}})
	got := m.Names()
	want := []string{hosts.LocalHost, "bx", "m4p"}
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Fatalf("got %v want %v", got, want)
	}
	m.Remove("bx")
	for _, n := range m.Names() {
		if n == "bx" {
			t.Fatal("a removed host must not be listed")
		}
	}
}

func TestHooksBelongToOneOwner(t *testing.T) {
	m := New(t.TempDir(), Hooks{})
	var replaced []string
	if err := m.SetHooks(Hooks{Replaced: func(h string) { replaced = append(replaced, h) }}); err != nil {
		t.Fatal(err)
	}
	if err := m.SetHooks(Hooks{Removed: func(string) {}}); !errors.Is(err, ErrHooksTaken) {
		t.Fatalf("a second owner must be refused: %v", err)
	}
	m.Apply([]hosts.HostCfg{{Name: "gpu", SSH: "a.invalid", SSHPort: 22, HerdrSession: "s"}})
	m.Apply([]hosts.HostCfg{{Name: "gpu", SSH: "b.invalid", SSHPort: 22, HerdrSession: "s"}})
	if len(replaced) != 1 || replaced[0] != "gpu" {
		t.Fatalf("the first owner's hooks stay in force: %v", replaced)
	}
	if err := New(t.TempDir(), Hooks{Removed: func(string) {}}).SetHooks(Hooks{}); !errors.Is(err, ErrHooksTaken) {
		t.Fatal("hooks given to New count as an owner")
	}
}
