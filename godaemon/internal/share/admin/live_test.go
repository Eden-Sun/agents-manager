package admin

import (
	"context"
	"errors"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"path/filepath"
	"testing"
	"time"
)

type fakeFences struct {
	*fakeAuth
	fence *ports.HostFence
	err   error
	asked []ports.HostID
}

func (f *fakeFences) Fence(_ context.Context, host ports.HostID) (*ports.HostFence, error) {
	f.asked = append(f.asked, host)
	return f.fence, f.err
}

type fakeLinks struct {
	up   map[string]bool
	path map[string]string
}

func (l fakeLinks) Connected(h string) bool    { return l.up[h] }
func (l fakeLinks) RemotePath(h string) string { return l.path[h] }

func TestConnsBuildAFencedConnFromTheLiveAuthority(t *testing.T) {
	fences := &fakeFences{fakeAuth: newFakeAuth("/home/u"), fence: &ports.HostFence{HostID: "m4p", Generation: 7, Ticket: 2}}
	r := &scriptedTransport{override: func(string) ([]byte, error, bool) { return []byte("ok"), nil, true }}
	c := Conns{Auth: fences, IO: r, Links: fakeLinks{up: map[string]bool{"m4p": true}, path: map[string]string{"m4p": "/opt/bin"}}, Instance: func() (string, bool) { return "dev", true }}
	conn, ok := c.HostConn(bg, "m4p")
	if !ok || conn.Fence.Generation != 7 || conn.Fence.Ticket != 2 || !conn.IsConnected() || conn.RemotePath() != "/opt/bin" {
		t.Fatalf("%+v %v", conn, ok)
	}
	if inst, has := conn.Instance(); inst != "dev" || !has {
		t.Fatalf("%q %v", inst, has)
	}
	if out, err := conn.ExecTimeout(bg, "true", time.Second); err != nil || string(out) != "ok" || r.Sent()[0] != "true" {
		t.Fatalf("%q %v %v", out, err, r.Sent())
	}
	fences.current.Store(false)
	if _, err := conn.ExecTimeout(bg, "true", time.Second); err == nil || len(r.Sent()) != 1 {
		t.Fatalf("a superseded fence must not reach ssh: %v %v", err, r.Sent())
	}
	if _, ok := c.HostConn(bg, "local"); ok {
		t.Fatal("local has no share conn")
	}
	fences.fence = nil
	if _, ok := c.HostConn(bg, "gone"); ok {
		t.Fatal("an unknown host has no conn")
	}
	if _, ok := (Conns{}).HostConn(bg, "m4p"); ok {
		t.Fatal("unwired conns must refuse")
	}
}

func TestLiveSiteEnvResolvesLocalAndRemoteSites(t *testing.T) {
	e := newTestEnv(t, "")
	f := e.fakeHost(t, "live-site", MinClaude, false)
	fences := &fakeFences{fakeAuth: f.conn.Auth.(*fakeAuth), fence: &f.conn.Fence}
	env := LiveSiteEnv{Store: e.store, DataDir: e.dataDir, Conns: Conns{Auth: fences, IO: f.conn.IO, Links: fakeLinks{up: map[string]bool{f.name: true}}}}
	if _, err := Resolve(bg, env, "nope"); !errors.Is(err, ErrNotShareBot) {
		t.Fatalf("%v", err)
	}
	if ob, ok := env.LocalOutbox("b1"); !ok || ob != filepath.Join(e.dataDir, "outbox", "b1") {
		t.Fatalf("%q %v", ob, ok)
	}
	if _, ok := env.LocalOutbox("../x"); ok {
		t.Fatal("a bot id that is not alphanumeric has no outbox")
	}
}

type idLookup map[string]map[string]string

func (l idLookup) LocalIdentityEnv(name string) (map[string]string, bool) {
	v, ok := l[name]
	return v, ok
}

type listerFunc func(host, kind string, identity *string, refresh bool) (map[string]any, error)

func (f listerFunc) List(_ context.Context, host, kind string, identity *string, refresh bool) (map[string]any, error) {
	return f(host, kind, identity, refresh)
}

func TestLiveIdentitiesAndModelsReachTheirSources(t *testing.T) {
	ids := LiveIdentities{Lookup: idLookup{"cc1": {"CLAUDE_CONFIG_DIR": "/x"}}}
	name := "cc1"
	if env, err := IdentityEnv(bg, ids, &name); err != nil || env["CLAUDE_CONFIG_DIR"] != "/x" {
		t.Fatalf("%v %v", env, err)
	}
	if env := ids.LocalIdentityEnv(bg, "missing"); env != nil {
		t.Fatalf("%v", env)
	}
	var seen []string
	m := LiveModels{Lister: listerFunc(func(host, kind string, identity *string, refresh bool) (map[string]any, error) {
		seen = append(seen, host+"|"+kind)
		if identity == nil || *identity != "cc1" || refresh {
			t.Fatalf("identity=%v refresh=%v", identity, refresh)
		}
		return map[string]any{"models": []any{map[string]any{"id": "claude-opus-5-5"}}}, nil
	})}
	if got := LatestOpus(bg, m, &name); got == "" || len(seen) != 1 || seen[0] != "local|claude" {
		t.Fatalf("%q %v", got, seen)
	}
	if LatestOpus(bg, LiveModels{}, nil) != "opus" {
		t.Fatal("an unwired lister falls back to the alias")
	}
}
