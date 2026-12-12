package quota

import (
	"context"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/hostauth"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/hosts"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports/portstest"
	qm "github.com/Eden-Sun/agents-manager/godaemon/internal/quota"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/quotaagy"
)

type h12CountStore struct{ gets, forgets int }

func (s *h12CountStore) SetFenced(string, string, qm.Quota, *qm.Fence) error { return nil }
func (s *h12CountStore) Get(string) (qm.Quota, bool)                         { s.gets++; return qm.Quota{}, true }
func (s *h12CountStore) Forget(string)                                       { s.forgets++ }

func TestSupersededAgyLogoutDoesNotTouchCredentialsQuotaOrEvents(t *testing.T) {
	home := t.TempDir()
	path := filepath.Join(home, quotaagy.TokenFile)
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	before := []byte("obvious-fake-credential-value")
	if err := os.WriteFile(path, before, 0600); err != nil {
		t.Fatal(err)
	}
	var calls atomic.Int32
	deps := rvLogoutDeps(home, func(context.Context, string) (*ports.HostFence, error) {
		return &ports.HostFence{HostID: ports.HostID(hosts.LocalHost), Generation: uint64(calls.Add(1))}, nil
	})
	store := &h12CountStore{}
	deps.Store = store
	var recorded, changed, events int
	deps.SetLoggedInQuiet = func(context.Context, string, ports.HostFence, bool) bool { recorded++; return true }
	deps.EmitHostChanged = func(context.Context, ports.HostFence) { changed++ }
	l := AgyLogout{Deps: deps, Token: rvLogoutProbe(home), Emit: func(context.Context, string, map[string]any) { events++ }}
	removed, err := l.Logout(context.Background(), hosts.LocalHost)
	if store.gets != 0 || store.forgets != 0 || recorded != 0 || changed != 0 || events != 0 {
		t.Fatalf("stale logout had side effects: gets=%d forgets=%d recorded=%d changed=%d events=%d", store.gets, store.forgets, recorded, changed, events)
	}
	got, readErr := os.ReadFile(path)
	if readErr != nil || string(got) != string(before) {
		t.Fatalf("credential changed: %q %v", got, readErr)
	}
	if removed || err != ErrAgyLogoutSuperseded {
		t.Fatalf("logout = %v, %v", removed, err)
	}
}

func TestAgyLogoutStopsWhenGenerationChangesBeforeTheWriteGate(t *testing.T) {
	home := t.TempDir()
	auth := hostauth.New(home, hostauth.Hooks{})
	const host = "synthetic-remote"
	auth.Apply([]hosts.HostCfg{{Name: host, SSH: "synthetic-target"}})
	deps := rvLogoutDeps(home, func(ctx context.Context, host string) (*ports.HostFence, error) {
		return auth.Fence(ctx, ports.HostID(host))
	})
	deps.RunIfCurrent = func(ctx context.Context, fence ports.HostFence, fn func(context.Context) error) (bool, error) {
		if _, ok := auth.Reconnect(host); !ok {
			t.Fatal("reconnect failed")
		}
		return auth.RunIfCurrent(ctx, fence, fn)
	}
	store := &h12CountStore{}
	deps.Store = store
	var recorded, changed, events int
	deps.SetLoggedInQuiet = func(context.Context, string, ports.HostFence, bool) bool { recorded++; return true }
	deps.EmitHostChanged = func(context.Context, ports.HostFence) { changed++ }
	log := portstest.NewCallLog()
	exec := portstest.NewFakeHostExecPort(log)
	exec.SetExecResult(RemoteLogoutScript, ports.ExecResult{Stdout: "AM_REMOVED"})
	token := &AgyTokenProbe{Exec: exec, Hosts: &tokenHosts{connected: true}}
	l := AgyLogout{Deps: deps, Token: token, Emit: func(context.Context, string, map[string]any) { events++ }}
	removed, err := l.Logout(context.Background(), host)
	if store.gets != 0 || store.forgets != 0 || recorded != 0 || changed != 0 || events != 0 || len(log.Snapshot()) != 0 {
		t.Fatalf("stale logout had side effects: gets=%d forgets=%d recorded=%d changed=%d events=%d exec=%d", store.gets, store.forgets, recorded, changed, events, len(log.Snapshot()))
	}
	if removed || err != ErrAgyLogoutSuperseded {
		t.Fatalf("logout = %v, %v", removed, err)
	}
}
