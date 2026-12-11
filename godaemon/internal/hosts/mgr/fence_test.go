//go:build unix

package mgr

import (
	"context"
	"io/fs"
	"net/netip"
	"sync"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/hostauth"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/hosts"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

type spyExec struct {
	mu     sync.Mutex
	fences []ports.HostFence
}

func (*spyExec) PortMode() ports.Mode { return ports.ModeLive }
func (s *spyExec) Exec(_ context.Context, f ports.HostFence, _ string, _ []byte) (ports.ExecResult, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.fences = append(s.fences, f)
	return ports.ExecResult{ExitCode: 1, Stderr: "spy"}, nil
}
func (*spyExec) WritePrivateFile(context.Context, ports.HostFence, string, []byte, fs.FileMode) error {
	return nil
}
func (*spyExec) ReadFile(context.Context, ports.HostFence, string, int64) ([]byte, error) {
	return nil, nil
}
func (s *spyExec) calls() []ports.HostFence {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]ports.HostFence(nil), s.fences...)
}

func unstartedRun(t *testing.T) (*Manager, *hostauth.Manager, *spyExec, *run) {
	t.Helper()
	auth := hostauth.New(t.TempDir(), hostauth.Hooks{})
	exec := &spyExec{}
	m, err := New(Config{Auth: auth, Exec: exec, SSH: &countingSSH{mode: ports.ModeLive}, Hooks: &recorder{}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(m.Shutdown)
	m.Apply([]hosts.HostCfg{gpuCfg()})
	m.mu.Lock()
	r := m.runs["gpu"]
	m.mu.Unlock()
	if r == nil || !m.isCurrent(r.ctx, r) {
		t.Fatal("the run must start current")
	}
	return m, auth, exec, r
}

func TestEnsureRemoteSessionOfTheCurrentRunExecsUnderItsOwnGeneration(t *testing.T) {
	m, _, exec, r := unstartedRun(t)
	if _, err := m.ensureRemoteSession(r.ctx, r); err == nil {
		t.Fatal("the spy exec fails the session")
	}
	got := exec.calls()
	if len(got) != 1 || got[0].Generation != r.gen {
		t.Fatalf("exec fences = %v, want one under generation %d", got, r.gen)
	}
}

func TestARunOvertakenBetweenIsCurrentAndFenceLeavesTheNewGenerationAlone(t *testing.T) {
	m, auth, exec, r := unstartedRun(t)
	ctx := context.Background()
	next, ok := auth.Reconnect("gpu")
	if !ok || next.Generation == r.gen {
		t.Fatalf("reconnect = %v %v", next, ok)
	}
	source := netip.MustParseAddr("100.64.0.9")
	if ok, err := auth.RecordSession(ctx, next, "/home/new", source); !ok || err != nil {
		t.Fatalf("record new generation: %v %v", ok, err)
	}
	if _, err := m.ensureRemoteSession(r.ctx, r); err == nil {
		t.Fatal("an overtaken run must stop instead of ensuring a session")
	}
	if got := exec.calls(); len(got) != 0 {
		t.Fatalf("an overtaken run must not exec its old script under any fence: %v", got)
	}
	if home, err := auth.Home(ctx, next); err != nil || home != "/home/new" {
		t.Fatalf("new generation home = %q %v", home, err)
	}
	if url, ok := auth.DaemonURL(ctx, next, 7788); !ok || url != "http://100.64.0.9:7788" {
		t.Fatalf("new generation ssh source was cleared: %q %v", url, ok)
	}
	if got := exec.calls(); len(got) != 0 {
		t.Fatalf("reading the new generation must not exec: %v", got)
	}
}
