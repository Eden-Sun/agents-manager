//go:build unix

package tools

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/hostexec"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/hosts"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

func remoteOverFakeSSH(t *testing.T, body string, limits Limits) *Remote {
	t.Helper()
	bin := filepath.Join(t.TempDir(), "ssh")
	if err := os.WriteFile(bin, []byte("#!/bin/sh\n"+body), 0o755); err != nil {
		t.Fatal(err)
	}
	port := hostexec.New(hostexec.Config{
		SSHBinary: bin,
		Resolve: func(id ports.HostID) (hostexec.HostEntry, bool) {
			return hostexec.HostEntry{Cfg: hosts.HostCfg{SSH: "gpu"}}, id == "gpu"
		},
	})
	r, err := NewRemote(RemoteConfig{
		Host:      "gpu",
		Fence:     ports.HostFence{HostID: "gpu"},
		Root:      t.TempDir(),
		Limits:    limits,
		Exec:      port,
		Connected: func() bool { return true },
	})
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func TestRemoteBashOutlivesTheHostExecDefaultTimeout(t *testing.T) {
	if testing.Short() {
		t.Skip("waits past hostexec's 30s default")
	}
	r := remoteOverFakeSSH(t, "sleep 31\nexec /bin/sh -s\n", Limits{Timeout: 40 * time.Second, OutputBytes: 4096})
	out, err := r.bash(context.Background(), "echo done")
	if err != nil || strings.TrimSpace(out) != "done" {
		t.Fatalf("bash past 30s: %q, %v", out, err)
	}
}

func TestRemoteNonZeroSSHExitIsAnErrorForEveryTool(t *testing.T) {
	r := remoteOverFakeSSH(t, "echo boom >&2\nexit 7\n", Limits{Timeout: 5 * time.Second, OutputBytes: 4096})
	ctx := context.Background()
	const want = "ssh gpu failed (exit 7): boom"
	if _, err := r.bash(ctx, "echo never"); err == nil || !strings.Contains(err.Error(), want) {
		t.Fatalf("bash: %v", err)
	}
	if _, err := r.read(ctx, "a.txt"); err == nil || !strings.Contains(err.Error(), want) {
		t.Fatalf("read: %v", err)
	}
	if err := r.write(ctx, "true", "x"); err == nil || !strings.Contains(err.Error(), want) {
		t.Fatalf("write: %v", err)
	}
}
