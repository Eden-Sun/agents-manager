//go:build !windows

package runaux

import (
	"context"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/hostexec"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/hosts"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

type fenceOnly struct{ gen uint64 }

func (f fenceOnly) Fence(_ context.Context, host string) (ports.HostFence, bool) {
	return ports.HostFence{HostID: host, Generation: f.gen}, true
}

func (f fenceOnly) IsCurrent(_ context.Context, fence ports.HostFence) bool {
	return fence.Generation == f.gen
}

func (f fenceOnly) Names(context.Context) []string { return []string{localHost} }

func (f fenceOnly) RemotePath(context.Context, ports.HostFence) (string, bool) { return "", true }

type prefixedExec struct {
	prefix string
	next   ports.HostExecPort
}

func (p prefixedExec) Exec(ctx context.Context, fence ports.HostFence, cmd string, stdin []byte) (ports.ExecResult, error) {
	return p.next.Exec(ctx, fence, p.prefix+cmd, stdin)
}

func (p prefixedExec) WritePrivateFile(ctx context.Context, fence ports.HostFence, path string, data []byte, mode os.FileMode) error {
	return p.next.WritePrivateFile(ctx, fence, path, data, mode)
}

func (p prefixedExec) ReadFile(ctx context.Context, fence ports.HostFence, path string, maxBytes int64) ([]byte, error) {
	return p.next.ReadFile(ctx, fence, path, maxBytes)
}

func (p prefixedExec) PortMode() ports.Mode { return ports.ModeLive }

func processAlive(pid int) bool {
	return syscall.Kill(pid, 0) == nil
}

func TestAHungLoginShellProbeTimesOutAndIsReaped(t *testing.T) {
	dir := t.TempDir()
	fake := filepath.Join(dir, "fake-sh")
	if err := os.WriteFile(fake, []byte("#!/bin/sh\necho $$ > \"$PIDFILE\"\nsleep 30\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	pidfile := filepath.Join(dir, "pid")
	prefix := "SHELL=" + hosts.SHQuote(fake) + " PIDFILE=" + hosts.SHQuote(pidfile) + "; export SHELL PIDFILE\n"
	m := &Models{ModelsDeps: ModelsDeps{
		Hosts: fenceOnly{gen: 7},
		Exec:  prefixedExec{prefix: prefix, next: hostexec.New(hostexec.Config{LocalGeneration: 7})},
	}}

	var pid int
	for _, timeout := range []time.Duration{200 * time.Millisecond, time.Second, 5 * time.Second, 20 * time.Second} {
		_ = os.Remove(pidfile)
		started := time.Now()
		_, err := m.resolveLocalExe(context.Background(), "codex", timeout)
		if err == nil {
			t.Fatal("a hung login shell must not resolve")
		}
		if time.Since(started) >= timeout+10*time.Second {
			t.Fatalf("timeout %s was not honoured: %v", timeout, time.Since(started))
		}
		if raw, rerr := os.ReadFile(pidfile); rerr == nil && strings.HasSuffix(string(raw), "\n") {
			if n, perr := strconv.Atoi(strings.TrimSpace(string(raw))); perr == nil {
				pid = n
				break
			}
		}
	}
	if pid == 0 {
		t.Fatal("no fake shell wrote its pid in four rounds")
	}
	deadline := time.Now().Add(5 * time.Second)
	for processAlive(pid) {
		if time.Now().After(deadline) {
			t.Fatalf("the hung login shell (pid %d) must be reaped after the timeout", pid)
		}
		time.Sleep(50 * time.Millisecond)
	}
}
