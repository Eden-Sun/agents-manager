package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/runners/events"
)

func TestPreviewProxyIsGuardedByTheSharedExternalAccess(t *testing.T) {
	c := hostsCore(t)
	if c.hosts.external == nil {
		t.Fatal("the hosts wiring must own the external access")
	}
	if c.preview.sources.access != c.hosts.external || c.preview.sources.lan != c.hosts.external {
		t.Fatal("the preview proxy and its LAN switch must use the one external access the hosts wiring built")
	}
	w := httptest.NewRecorder()
	r := httptest.NewRequest(http.MethodGet, "http://agm.example/", nil)
	r.RemoteAddr = "100.64.0.9:44321"
	c.preview.proxy.Handler().ServeHTTP(w, r)
	if w.Code != http.StatusForbidden || w.Body.String() != `{"error":"external_access_disabled"}`+"\n" {
		t.Fatalf("with the shared external access off the proxy answers like Rust, got %d %q", w.Code, w.Body.String())
	}
}

func TestBotStatusSendNowFlagsReadTheHostsConfigStore(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct {
		name       string
		toml       string
		codex, agy bool
	}{
		{"defaults", liveHostsConfig, false, true},
		{"both flipped", liveHostsConfig + "\n[codex]\ninstant_interrupt = true\n\n[agy]\nsend_now_steer = false\n", true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := shadowCore(t, func(o *options) {
				if err := os.WriteFile(filepath.Join(o.dataDir, "config.toml"), []byte(tc.toml), 0o600); err != nil {
					t.Fatal(err)
				}
			})
			flags := c.events.status.Flags
			if flags == nil {
				t.Fatal("the bot_status send-now flags must be wired")
			}
			cfg, err := c.hosts.cfg.Get()
			if err != nil || cfg.Codex.InstantInterrupt != tc.codex || cfg.Agy.SendNowSteer != tc.agy {
				t.Fatalf("the hosts config store reads %+v %+v (%v)", cfg.Codex, cfg.Agy, err)
			}
			if codex, agy := flags.SendNowFlags(ctx); codex != tc.codex || agy != tc.agy {
				t.Fatalf("codex instant interrupt %v, agy send-now steer %v; want %v, %v from the hosts config store", codex, agy, tc.codex, tc.agy)
			}
		})
	}
}

type subscribedSessions struct {
	events.Sessions
	mu      sync.Mutex
	clients []string
}

func (s *subscribedSessions) Client(_ context.Context, host, session string) (events.Client, bool) {
	s.mu.Lock()
	s.clients = append(s.clients, host+"/"+session)
	s.mu.Unlock()
	return nil, false
}

func (s *subscribedSessions) asked(want string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, got := range s.clients {
		if got == want {
			return true
		}
	}
	return false
}

func TestAConnectedHostGetsItsGlobalSubscriptionBeforeDetection(t *testing.T) {
	c := hostsCore(t)
	if c.events.runtime == nil {
		t.Fatal("the events runtime must be built in the shadow assembly")
	}
	runRecovery(t, c)
	rec := &subscribedSessions{Sessions: c.events.in.Sessions}
	c.events.in.Sessions = rec
	c.hosts.conns.peers.BeforeDetect(context.Background(), "gpu")
	deadline := time.Now().Add(10 * time.Second)
	for !rec.asked("gpu/am-gpu") {
		if time.Now().After(deadline) {
			t.Fatalf("connecting gpu must start its global subscription on its configured session, clients asked: %v", rec.clients)
		}
		time.Sleep(5 * time.Millisecond)
	}
	if left := c.shutdown(nil); len(left) != 0 {
		t.Fatalf("still running after shutdown: %v", left)
	}
}
