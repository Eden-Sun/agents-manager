package hostwire

import (
	"context"
	"encoding/json"
	"sync/atomic"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/hosts"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/hosts/mgr"
)

func TestEventSessionsMirrorRustSessionLookupsAndCountActiveRuns(t *testing.T) {
	s, c := fixture(t)
	var up atomic.Bool
	link := &LocalLink{Local: up.Load, Remote: c}
	s.Conns = link
	e := EventSessions{Sessions: s}
	ctx := context.Background()
	if _, ok := e.Client(ctx, hosts.LocalHost, "agents-manager"); ok {
		t.Fatal("without a client source there is no herdr client")
	}
	if got, ok := e.SessionFor(ctx, "gpu"); !ok || got != "am-remote" {
		t.Fatalf("SessionFor(gpu) = %q %v", got, ok)
	}
	if e.HostConnected(ctx, hosts.LocalHost) {
		t.Fatal("local follows the main subscription flag, which starts down")
	}
	up.Store(true)
	if !e.HostConnected(ctx, hosts.LocalHost) || !e.HostConnected(ctx, "gpu") || e.HostConnected(ctx, "nope") {
		t.Fatal("host connectivity must follow the link and the remote status")
	}
	if got, ok := e.SessionForRun(ctx, "r-empty"); !ok || got != "default" {
		t.Fatalf("an empty run session falls back to the bot session, got %q %v", got, ok)
	}
	if _, ok := e.SessionForRun(ctx, "missing"); ok {
		t.Fatal("an unknown run has no session")
	}
	if n, err := e.ActiveRuns(ctx, hosts.LocalHost, "no-pane", "pinned", "agents-manager"); err != nil || n != 0 {
		t.Fatalf("ActiveRuns = %d %v", n, err)
	}
}

func TestDaemonStatusHasRustShape(t *testing.T) {
	s, c := fixture(t)
	c["gpu"] = mgr.Status{Error: "ssh down", DisconnectedSince: "2026-12-10T00:00:00Z"}
	link := &LocalLink{Local: func() bool { return true }, Remote: c}
	s.Conns = link
	s.DefaultConnected.Store(true)
	raw, _ := json.Marshal(s.DaemonStatus())
	want := `{"default_connected":true,"herdr_connected":true,"hosts":{"gpu":{"connected":false,"disconnected_since":"2026-12-10T00:00:00Z","error":"ssh down"},"local":{"connected":true,"disconnected_since":null,"error":null}}}`
	if string(raw) != want {
		t.Fatalf("daemon_status =\n%s\nwant\n%s", raw, want)
	}
}
