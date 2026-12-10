package admin

import (
	"bytes"
	"context"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

type shTransport struct {
	home  string
	calls atomic.Int64
}

func (s *shTransport) run(script string, stdin []byte) ([]byte, error) {
	s.calls.Add(1)
	cmd := exec.Command("/bin/sh", "-c", script)
	cmd.Env = append(os.Environ(), "HOME="+s.home, "TMPDIR="+s.home)
	if stdin != nil {
		cmd.Stdin = bytes.NewReader(stdin)
	}
	var out bytes.Buffer
	cmd.Stdout = &out
	_ = cmd.Run()
	return out.Bytes(), nil
}

func (s *shTransport) Exec(_ context.Context, _ ports.HostFence, script string, stdin []byte, _ time.Duration) ([]byte, error) {
	return s.run(script, stdin)
}

func (s *shTransport) Stream(_ context.Context, _ ports.HostFence, script string, stdin []byte) (io.ReadCloser, error) {
	out, err := s.run(script, stdin)
	if err != nil {
		return nil, err
	}
	return io.NopCloser(bytes.NewReader(out)), nil
}

type fakeAuth struct {
	mu      sync.RWMutex
	current atomic.Bool
	home    string
	homeErr error
}

func newFakeAuth(home string) *fakeAuth {
	a := &fakeAuth{home: home}
	a.current.Store(true)
	return a
}

func (a *fakeAuth) RunIfCurrent(ctx context.Context, _ ports.HostFence, fn func(context.Context) error) (bool, error) {
	a.mu.RLock()
	defer a.mu.RUnlock()
	if !a.current.Load() {
		return false, nil
	}
	return true, fn(ctx)
}

func (a *fakeAuth) IsCurrent(context.Context, ports.HostFence) (bool, error) {
	return a.current.Load(), nil
}

func (a *fakeAuth) Home(context.Context, ports.HostFence) (string, error) {
	return a.home, a.homeErr
}

type fakeInfo struct {
	connected  atomic.Bool
	remotePath string
	instance   string
	hasInst    bool
}

func (i *fakeInfo) Connected(string) bool    { return i.connected.Load() }
func (i *fakeInfo) RemotePath(string) string { return i.remotePath }
func (i *fakeInfo) Instance() (string, bool) { return i.instance, i.hasInst }

type testRemote struct {
	site    *RemoteSite
	auth    *fakeAuth
	info    *fakeInfo
	tr      *shTransport
	scratch string
}

func newTestConn(scratch, host string) (*FencedConn, *fakeAuth, *fakeInfo, *shTransport) {
	auth := newFakeAuth(scratch)
	info := &fakeInfo{}
	info.connected.Store(true)
	tr := &shTransport{home: scratch}
	return &FencedConn{Fence: ports.HostFence{HostID: host, Generation: 1}, Auth: auth, IO: tr, Info: info}, auth, info, tr
}

func makeTestRemoteSite(t *testing.T, host string) testRemote {
	t.Helper()
	scratch := t.TempDir()
	conn, auth, info, tr := newTestConn(scratch, host)
	ws := filepath.Join(scratch, "shared-bots/my-bot")
	ob := filepath.Join(scratch, ".config/agents-manager/outbox/my-bot")
	for _, d := range []string{ws, ob} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	return testRemote{
		site:    &RemoteSite{Conn: conn, Host: host, Home: scratch, Root: filepath.Join(scratch, ".config/agents-manager"), Workspace: ws, Outbox: ob},
		auth:    auth,
		info:    info,
		tr:      tr,
		scratch: scratch,
	}
}

type scriptedTransport struct {
	inner    *shTransport
	mu       sync.Mutex
	sent     []string
	override func(script string) ([]byte, error, bool)
}

func (s *scriptedTransport) record(script string) ([]byte, error, bool) {
	s.mu.Lock()
	s.sent = append(s.sent, script)
	o := s.override
	s.mu.Unlock()
	if o == nil {
		return nil, nil, false
	}
	return o(script)
}

func (s *scriptedTransport) Sent() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.sent...)
}

func (s *scriptedTransport) Exec(ctx context.Context, f ports.HostFence, script string, stdin []byte, timeout time.Duration) ([]byte, error) {
	if out, err, ok := s.record(script); ok {
		return out, err
	}
	return s.inner.Exec(ctx, f, script, stdin, timeout)
}

func (s *scriptedTransport) Stream(ctx context.Context, f ports.HostFence, script string, stdin []byte) (io.ReadCloser, error) {
	if out, err, ok := s.record(script); ok {
		if err != nil {
			return nil, err
		}
		return io.NopCloser(bytes.NewReader(out)), nil
	}
	return s.inner.Stream(ctx, f, script, stdin)
}

func versionOverride(version *string, managed *string, managedErr *error, mu *sync.Mutex) func(string) ([]byte, error, bool) {
	return func(script string) ([]byte, error, bool) {
		mu.Lock()
		defer mu.Unlock()
		if strings.Contains(script, "claude --version") {
			return []byte(*version), nil, true
		}
		if strings.Contains(script, "managed-settings") {
			return []byte(*managed), *managedErr, true
		}
		return nil, nil, false
	}
}
