package main

import (
	"context"
	"net"
	"net/netip"
	"sync"
	"testing"
	"time"
)

type listenRecorder struct {
	mu    sync.Mutex
	addrs []netip.AddrPort
}

func (r *listenRecorder) listen(_ context.Context, addr netip.AddrPort, _ bool) (net.Listener, error) {
	r.mu.Lock()
	r.addrs = append(r.addrs, addr)
	r.mu.Unlock()
	return net.Listen("tcp", "127.0.0.1:0")
}

func (r *listenRecorder) count() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.addrs)
}

func externalFixture(c *core) *listenRecorder {
	rec := &listenRecorder{}
	c.outbound.listen = rec.listen
	c.outbound.interfaces = func() ([]netip.Addr, error) { return []netip.Addr{netip.MustParseAddr("10.9.8.7")}, nil }
	c.outbound.previewLoopback = func(context.Context, uint16) bool { return true }
	return rec
}

func TestLiveExternalAccessLoadsThePersistedSettingAndRegistersTheRefreshLoop(t *testing.T) {
	var rec *listenRecorder
	c := liveHostCore(t, "[server]\nexternal_access = true", func(c *core) { rec = externalFixture(c) })
	if !hasLoop(c, externalRefreshLoopName) {
		t.Fatal("live assembly must register the external interface refresh loop")
	}
	if err := recoverStep(t, c, "external-access-start").run(context.Background()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(c.state.Stop)
	if !c.hosts.external.Enabled() {
		t.Fatal("persisted external_access=true must start the external listeners")
	}
	if rec.count() == 0 {
		t.Fatal("no external listener was bound")
	}
}

func TestLiveExternalAccessStaysOffWhenTheSettingIsOffAndSeedsAnUnsetOne(t *testing.T) {
	for name, tc := range map[string]struct {
		config   string
		existing bool
		want     bool
	}{
		"explicit off":        {"[server]\nexternal_access = false", true, false},
		"unset on an upgrade": {"", true, true},
		"unset on a new one":  {"", false, false},
	} {
		t.Run(name, func(t *testing.T) {
			var rec *listenRecorder
			c := liveHostCore(t, tc.config, func(c *core) {
				rec = externalFixture(c)
				c.opts.existingInstall = tc.existing
			})
			if err := recoverStep(t, c, "external-access-start").run(context.Background()); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(c.state.Stop)
			if got := c.hosts.external.Enabled(); got != tc.want {
				t.Fatalf("enabled = %v, want %v", got, tc.want)
			}
			cfg, err := c.hosts.cfg.Get()
			if err != nil || cfg.Server.ExternalAccess == nil || *cfg.Server.ExternalAccess != tc.want {
				t.Fatalf("the decision must be persisted, got %v err=%v", cfg.Server.ExternalAccess, err)
			}
			if !tc.want && rec.count() != 0 {
				t.Fatal("a disabled setting must not bind external listeners")
			}
		})
	}
}

func TestLiveRefreshLoopRebindsAfterTheStartupAttemptFailed(t *testing.T) {
	failing := true
	c := liveHostCore(t, "[server]\nexternal_access = true", func(c *core) {
		externalFixture(c)
		c.outbound.interfaces = func() ([]netip.Addr, error) {
			if failing {
				return nil, context.DeadlineExceeded
			}
			return []netip.Addr{netip.MustParseAddr("10.9.8.7")}, nil
		}
	})
	if err := recoverStep(t, c, "external-access-start").run(context.Background()); err != nil {
		t.Fatal(err)
	}
	if c.hosts.external.Enabled() {
		t.Fatal("startup with no interface list must not enable")
	}
	failing = false
	var refresh loop
	for _, l := range c.loops {
		if l.name == externalRefreshLoopName {
			refresh = l
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { refresh.run(ctx); close(done) }()
	deadline := time.Now().Add(15 * time.Second)
	for !c.hosts.external.Enabled() && time.Now().Before(deadline) {
		time.Sleep(50 * time.Millisecond)
	}
	cancel()
	<-done
	c.state.Stop()
	if !c.hosts.external.Enabled() {
		t.Fatal("the refresh loop never retried the failed startup")
	}
}

func TestShadowAssemblyHasNoExternalAccess(t *testing.T) {
	c := shadowCore(t, nil)
	if hasLoop(c, externalRefreshLoopName) {
		t.Fatal("shadow must not register the external refresh loop")
	}
	_ = recoverStep(t, c, "external-access-start").run(context.Background())
	if c.hosts.external.Enabled() {
		t.Fatal("shadow must never enable external access")
	}
}
