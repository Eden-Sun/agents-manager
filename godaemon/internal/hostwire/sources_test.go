package hostwire

import (
	"context"
	"reflect"
	"slices"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/hosts"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/hosts/mgr"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/tools"
)

func TestLinksListLocalFirstThenByNameWithTheirConnectionState(t *testing.T) {
	s, c := fixture(t)
	s.Auth.Apply([]hosts.HostCfg{
		{Name: "gpu", SSH: "u@gpu", SSHPort: 22, HerdrSession: "am-remote"},
		{Name: "alpha", SSH: "u@alpha", SSHPort: 22, HerdrSession: "am-remote"},
	})
	c["gpu"] = mgr.Status{Connected: false}
	got, err := s.Links()
	if err != nil {
		t.Fatal(err)
	}
	want := []HostLink{{hosts.LocalHost, true}, {"alpha", false}, {"gpu", false}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("links = %v, want %v", got, want)
	}
	s.Conns = nil
	if _, err := s.Links(); err != ErrNotWired {
		t.Fatalf("unwired sessions must not report an empty host list, got %v", err)
	}
}

func TestConnectedAtNeedsTheCurrentGenerationAndAConnectedRun(t *testing.T) {
	s, c := fixture(t)
	a := Authority{Manager: s.Auth, Conns: c}
	ctx := context.Background()
	fence, err := s.Auth.CurrentFence(ctx, "gpu")
	if err != nil || fence == nil {
		t.Fatalf("fence = %v %v", fence, err)
	}
	if !a.ConnectedAt(*fence) {
		t.Fatal("current generation with a connected run is connected")
	}
	c["gpu"] = mgr.Status{}
	if a.ConnectedAt(*fence) {
		t.Fatal("a disconnected run is not connected")
	}
	c["gpu"] = mgr.Status{Connected: true}
	if _, ok := s.Auth.Reconnect("gpu"); !ok {
		t.Fatal("reconnect")
	}
	if a.ConnectedAt(*fence) {
		t.Fatal("a stale generation is never connected")
	}
	delete(c, "gpu")
	next, _ := s.Auth.CurrentFence(ctx, "gpu")
	if a.ConnectedAt(*next) {
		t.Fatal("a host without a connection status is not connected")
	}
	if (Authority{}).ConnectedAt(*next) {
		t.Fatal("an unwired authority is never connected")
	}
}

func TestGuardPendingReplacesPerHostAndSnapshotsSorted(t *testing.T) {
	var g GuardPending
	g.SetHost("m4p", []PendingRestart{{BotID: "b2", RunID: "r2"}, {BotID: "b1", RunID: "r1"}})
	g.SetHost("alpha", []PendingRestart{{BotID: "b9", RunID: "r9"}})
	got := g.Snapshot()
	want := []HostPending{
		{"alpha", PendingRestart{BotID: "b9", RunID: "r9"}},
		{"m4p", PendingRestart{BotID: "b1", RunID: "r1"}},
		{"m4p", PendingRestart{BotID: "b2", RunID: "r2"}},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("snapshot = %v", got)
	}
	g.SetHost("m4p", []PendingRestart{{BotID: "b3", RunID: "r3"}})
	g.SetHost("alpha", nil)
	if got := g.Snapshot(); !reflect.DeepEqual(got, []HostPending{{"m4p", PendingRestart{BotID: "b3", RunID: "r3"}}}) {
		t.Fatalf("a host's list is replaced whole and an empty one clears it: %v", got)
	}
}

func TestIdentitiesResolveConfigShellAndBuiltinLikeRustIdentityForHost(t *testing.T) {
	ctx := context.Background()
	cache := tools.NewCache()
	cfg := []tools.Identity{
		{Name: "cc1", Kind: "claude", Host: "gpu", Env: map[string]string{"CLAUDE_CONFIG_DIR": "/c1"}, Args: []string{"--x"}},
		{Name: "co1", Kind: "codex"},
	}
	ids := Identities{Tools: cache, Config: func() ([]tools.Identity, error) { return cfg, nil }}
	got, err := ids.IdentityForHost(ctx, "gpu", "cc1")
	if err != nil || got == nil || got.Host != "gpu" || got.Env["CLAUDE_CONFIG_DIR"] != "/c1" || !slices.Equal(got.Args, []string{"--x"}) {
		t.Fatalf("host-bound config identity = %+v %v", got, err)
	}
	if got, _ := ids.IdentityForHost(ctx, "m4p", "cc1"); got != nil {
		t.Fatalf("an identity bound to another host is not resolved: %+v", got)
	}
	if got, _ := ids.IdentityForHost(ctx, "m4p", "co1"); got == nil || got.Kind != "codex" {
		t.Fatalf("a hostless identity applies to every host: %+v", got)
	}
	if got, _ := ids.IdentityForHost(ctx, "m4p", tools.AgyDefaultIdentity); got == nil || got.Kind != "agy" {
		t.Fatalf("the builtin agy identity is always there: %+v", got)
	}
	if got, _ := ids.IdentityForHost(ctx, "m4p", "agy"); got == nil || got.Name != "agy" || got.Kind != "agy" {
		t.Fatalf("the bare agy name falls back to an agy identity: %+v", got)
	}
	if got, _ := ids.IdentityForHost(ctx, "m4p", "nope"); got != nil {
		t.Fatalf("unknown = %+v", got)
	}
	if _, err := (Identities{}).IdentityForHost(ctx, "m4p", "co1"); err != ErrNotWired {
		t.Fatalf("unwired = %v", err)
	}
}
