package quota

import (
	"context"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/hosts"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/localfs"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	qm "github.com/Eden-Sun/agents-manager/godaemon/internal/quota"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/quotaagy"
)

type rvLocks struct {
	mu sync.Mutex
	m  map[string]*sync.Mutex
}

func (l *rvLocks) Lock(key string) func() {
	l.mu.Lock()
	if l.m == nil {
		l.m = map[string]*sync.Mutex{}
	}
	m, ok := l.m[key]
	if !ok {
		m = &sync.Mutex{}
		l.m[key] = m
	}
	l.mu.Unlock()
	m.Lock()
	return m.Unlock
}

type rvStore struct{}

func (rvStore) SetFenced(string, string, qm.Quota, *qm.Fence) error { return nil }
func (rvStore) Get(string) (qm.Quota, bool)                         { return qm.Quota{}, false }
func (rvStore) Forget(string)                                       {}

func rvLogoutDeps(home string, fenceFn func(ctx context.Context, host string) (*ports.HostFence, error)) AgyDeps {
	return AgyDeps{
		Fence: fenceFn,
		RunIfCurrent: func(ctx context.Context, _ ports.HostFence, fn func(context.Context) error) (bool, error) {
			return true, fn(ctx)
		},
		Store:            rvStore{},
		SetLoggedInQuiet: func(context.Context, string, ports.HostFence, bool) bool { return false },
		EmitHostChanged:  func(context.Context, ports.HostFence) {},
		Locks:            &rvLocks{},
		Probes:           nil,
		Tools:            nil,
	}
}

func rvLogoutProbe(home string) *AgyTokenProbe {
	return &AgyTokenProbe{
		Files: localfs.New(),
		Hosts: &tokenHosts{home: home},
		GOOS:  "linux",
	}
}

func rvFixedFence(gen uint64) func(context.Context, string) (*ports.HostFence, error) {
	return func(_ context.Context, _ string) (*ports.HostFence, error) {
		return &ports.HostFence{HostID: ports.HostID(hosts.LocalHost), Generation: gen}, nil
	}
}

func TestRvAgyLogoutRemovesOnlyTheCredentialFile(t *testing.T) {
	home := t.TempDir()
	tokenPath := filepath.Join(home, quotaagy.TokenFile)
	if err := os.MkdirAll(filepath.Dir(tokenPath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(tokenPath, []byte("secret"), 0o600); err != nil {
		t.Fatal(err)
	}
	sibling := filepath.Join(home, ".gemini", "settings.json")
	if err := os.WriteFile(sibling, []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	logout := AgyLogout{Deps: rvLogoutDeps(home, rvFixedFence(1)), Token: rvLogoutProbe(home)}

	removed, err := logout.Logout(context.Background(), hosts.LocalHost)
	if err != nil || !removed {
		t.Fatalf("first logout = %v, %v; want true, nil", removed, err)
	}
	if _, err := os.Stat(tokenPath); !os.IsNotExist(err) {
		t.Fatalf("credential file must be gone, stat err = %v", err)
	}
	if _, err := os.Stat(sibling); err != nil {
		t.Fatalf("sibling file must survive: %v", err)
	}
	if st, err := os.Stat(filepath.Join(home, ".gemini")); err != nil || !st.IsDir() {
		t.Fatalf(".gemini dir must survive: %v %v", st, err)
	}

	removed, err = logout.Logout(context.Background(), hosts.LocalHost)
	if err != nil || removed {
		t.Fatalf("second logout = %v, %v; want false, nil", removed, err)
	}
}

func TestRvAgyLogoutSupersededWhileWaitingLeavesTheFile(t *testing.T) {
	home := t.TempDir()
	tokenPath := filepath.Join(home, quotaagy.TokenFile)
	if err := os.MkdirAll(filepath.Dir(tokenPath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(tokenPath, []byte("secret"), 0o600); err != nil {
		t.Fatal(err)
	}
	var calls atomic.Int32
	fenceFn := func(_ context.Context, _ string) (*ports.HostFence, error) {
		gen := uint64(calls.Add(1))
		return &ports.HostFence{HostID: ports.HostID(hosts.LocalHost), Generation: gen}, nil
	}
	logout := AgyLogout{Deps: rvLogoutDeps(home, fenceFn), Token: rvLogoutProbe(home)}

	removed, err := logout.Logout(context.Background(), hosts.LocalHost)
	if removed {
		t.Fatal("superseded logout must not report removal")
	}
	if err != ErrAgyLogoutSuperseded {
		t.Fatalf("err = %v, want ErrAgyLogoutSuperseded", err)
	}
	if _, err := os.Stat(tokenPath); err != nil {
		t.Fatalf("credential file must survive a superseded logout: %v", err)
	}
}

func TestRvRemoteLogoutScriptMatchesRust(t *testing.T) {
	want := "f=\"$HOME/.gemini/antigravity-cli/antigravity-oauth-token\"; r=0; " +
		"if [ -e \"$f\" ] || [ -L \"$f\" ]; then rm -f \"$f\" && r=1 || { echo AM_FAILED; exit 0; }; fi; " +
		"if command -v security >/dev/null 2>&1 && security find-generic-password -s gemini -a antigravity >/dev/null 2>&1; then " +
		"security delete-generic-password -s gemini -a antigravity >/dev/null 2>&1 && r=1 || { echo AM_FAILED; exit 0; }; fi; " +
		"[ $r = 1 ] && echo AM_REMOVED || echo AM_ABSENT"
	if RemoteLogoutScript != want {
		t.Fatalf("remote logout script drifted from Rust REMOTE_LOGOUT_SCRIPT:\n got %q\nwant %q", RemoteLogoutScript, want)
	}
}
