package main

import (
	"context"
	"errors"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/hostauth"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/hosts"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/hosts/hostloops"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/hosts/mgr"
)

func TestHostConnsRegisterTheSupervisorAndTheFivePollers(t *testing.T) {
	c := shadowCore(t, nil)
	var names []string
	for _, l := range c.loops {
		names = append(names, l.name)
	}
	for _, want := range []string{mgr.LoopName, hostloops.DetectLoop, hostloops.AliasLoop, hostloops.BaselineLoop, hostloops.VersionLoop, hostloops.PermsLoop} {
		if !slices.Contains(names, want) {
			t.Fatalf("loop %s is not scheduled: %v", want, names)
		}
	}
	if c.hosts.conns.mgr.Authority() != c.hosts.auth {
		t.Fatal("mgr must use the core's only hostauth")
	}
	if err := c.hosts.auth.SetHooks(hostauth.Hooks{}); err == nil {
		t.Fatal("the mgr already owns the hostauth hooks; a second owner must be refused")
	}
}

func TestShadowHostConnsNeverReachOut(t *testing.T) {
	c := shadowCore(t, nil)
	m := c.hosts.conns.mgr
	if !m.Replay() {
		t.Fatal("shadow mgr must be in replay mode")
	}
	m.Apply([]hosts.HostCfg{{Name: "gpu", SSH: "gpu.invalid", SSHPort: 22, HerdrSession: "s"}})
	ctx, cancel := context.WithCancel(context.Background())
	joined := make(chan struct{})
	go func() {
		m.Run(ctx)
		close(joined)
	}()
	if st, ok := m.StatusOf("gpu"); !ok || st.Connected || st.Error != mgr.ReplayError {
		t.Fatalf("status %+v %v", st, ok)
	}
	if _, msg, ok := m.Reconnect(ctx, "gpu"); !ok || msg != mgr.ReplayError {
		t.Fatalf("reconnect %q %v", msg, ok)
	}
	if connected, msg, ok := m.Reconnect(ctx, hosts.LocalHost); !ok || connected || msg != mgr.ReplayError {
		t.Fatalf("local reconnect %v %q %v", connected, msg, ok)
	}
	c.hosts.conns.loops.RefreshVersions(ctx)
	cancel()
	<-joined
	if n := c.deny.Calls(); n != 0 {
		t.Fatalf("shadow host connections reached out %d times", n)
	}
}

type hostOrder struct {
	mu  sync.Mutex
	got []string
}

func (o *hostOrder) add(s string) {
	o.mu.Lock()
	o.got = append(o.got, s)
	o.mu.Unlock()
}

func TestHostConnectedCallsThePeersInTheRustOrder(t *testing.T) {
	c := shadowCore(t, nil)
	h := c.hosts.conns
	p := h.peers
	if got := p.missing(); len(got) != len(hostConnGaps) {
		t.Fatalf("unwired peers %v, gaps %v", got, hostConnGaps)
	}
	for _, name := range p.missing() {
		if hostConnGaps[name] == "" {
			t.Errorf("%s is unwired but has no hostConnGaps entry", name)
		}
	}
	c.state.Startup.SetReady(true)
	p.Reconcile, p.BeforeDetect = nil, nil
	p.BeforeTighten, p.RefreshShims, p.AfterTighten = nil, nil, nil
	o := &hostOrder{}
	p.RearmRelay = func(context.Context, string) { o.add("rearm") }
	p.Autostart = func(_ context.Context, host string, reconciled bool) {
		if reconciled {
			o.add("autostart " + host + " reconciled")
		} else {
			o.add("autostart " + host + " unreconciled")
		}
	}
	h.hooks.HostConnected(context.Background(), "gpu")
	if !slices.Equal(o.got, []string{"autostart gpu unreconciled"}) {
		t.Fatalf("an unwired reconcile counts as failed: no relay rearm, autostart told so: %v", o.got)
	}
	if err := (hostConnHooks{p: p, c: c}).Reconcile(context.Background(), "gpu"); !errors.Is(err, errReconcileUnwired) {
		t.Fatal(err)
	}

	o.got = nil
	p.Reconcile = func(context.Context, string) error { o.add("reconcile"); return nil }
	p.BeforeDetect = func(context.Context, string) { o.add("before-detect") }
	p.BeforeTighten = func(context.Context, string) { o.add("before-tighten") }
	p.AfterTighten = func(context.Context, string) { o.add("after-tighten") }
	p.RefreshShims = func(context.Context, string) {}
	c.state.Startup.SetReady(false)
	done := make(chan struct{})
	go func() {
		h.hooks.HostConnected(context.Background(), "gpu")
		close(done)
	}()
	select {
	case <-done:
		t.Fatal("autostart must wait for startup readiness")
	case <-time.After(100 * time.Millisecond):
	}
	c.state.Startup.SetReady(true)
	<-done
	if want := []string{"reconcile", "rearm", "before-detect", "before-tighten", "after-tighten", "autostart gpu reconciled"}; !slices.Equal(o.got, want) {
		t.Fatalf("got %v, want %v", o.got, want)
	}
	if got := p.missing(); len(got) != 0 {
		t.Fatalf("missing %v", got)
	}
}

func TestHostConnectedCanceledBeforeStartupIsReadyNeverAutostarts(t *testing.T) {
	c := shadowCore(t, nil)
	p := c.hosts.conns.peers
	c.state.Startup.SetReady(false)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var autostarted bool
	p.AfterTighten = func(context.Context, string) { cancel() }
	p.Autostart = func(context.Context, string, bool) { autostarted = true }
	c.hosts.conns.hooks.HostConnected(ctx, "gpu")
	if autostarted {
		t.Fatal("a host-connected job canceled while waiting for startup must not autostart")
	}
}

func TestHostConnectedCanceledThenReadyNeverAutostarts(t *testing.T) {
	c := shadowCore(t, nil)
	p := c.hosts.conns.peers
	var autostarts int
	p.Autostart = func(context.Context, string, bool) { autostarts++ }
	for i := 0; i < 64; i++ {
		c.state.Startup.SetReady(false)
		ctx, cancel := context.WithCancel(context.Background())
		p.AfterTighten = func(context.Context, string) {
			cancel()
			c.state.Startup.SetReady(true)
		}
		c.hosts.conns.hooks.HostConnected(ctx, "gpu")
	}
	if autostarts != 0 {
		t.Fatalf("a job canceled before startup turned ready autostarted %d/64 times", autostarts)
	}
}
