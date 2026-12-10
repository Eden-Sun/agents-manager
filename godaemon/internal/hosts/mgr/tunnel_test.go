//go:build unix

package mgr

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/hosts"
)

func connectedGPU(t *testing.T) (*Manager, string) {
	t.Helper()
	log := filepath.Join(t.TempDir(), "ssh.log")
	m, _ := newTestManager(t, false, serveLocalPing(t))
	t.Setenv("AM_MGR_SSH_LOG", log)
	m.Apply([]hosts.HostCfg{gpuCfg()})
	waitFor(t, "connected", func() bool {
		st, _ := m.StatusOf("gpu")
		return st.Connected
	})
	if err := os.WriteFile(m.ctlPath("gpu"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	return m, log
}

func sshLog(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	return string(b)
}

func TestTunnelOpenForwardsAFreeLoopbackPortThroughTheMasterAndRecordsTheGeneration(t *testing.T) {
	m, log := connectedGPU(t)
	tu := Tunnel{M: m}
	local, gen, err := tu.Open(context.Background(), "gpu", 5173)
	if err != nil || local == 0 {
		t.Fatalf("open: %d %v", local, err)
	}
	fence, err := m.Authority().Fence(context.Background(), "gpu")
	if err != nil || fence == nil || gen != fence.Generation {
		t.Fatalf("generation %d, fence %v %v", gen, fence, err)
	}
	want := fmt.Sprintf("-S %s -O forward -L 127.0.0.1:%d:127.0.0.1:5173 ", m.ctlPath("gpu"), local)
	if got := sshLog(t, log); !strings.Contains(got, want) || !strings.HasSuffix(strings.TrimSpace(got), "gpu.invalid") {
		t.Fatalf("ssh args:\n%s\nwant %s", got, want)
	}
	tu.Close(context.Background(), "gpu", local, 5173)
	if got := sshLog(t, log); !strings.Contains(got, fmt.Sprintf("-O cancel -L 127.0.0.1:%d:127.0.0.1:5173 ", local)) {
		t.Fatalf("cancel args:\n%s", got)
	}
}

func TestTunnelGenerationFollowsReconnectsAndIsUnknownWhileDown(t *testing.T) {
	m, _ := connectedGPU(t)
	tu := Tunnel{M: m}
	first, ok := tu.Generation(context.Background(), "gpu")
	if !ok {
		t.Fatal("connected host must report its generation")
	}
	if connected, errMsg, ok := m.Reconnect(context.Background(), "gpu"); !ok || !connected {
		t.Fatalf("reconnect: %v %q", connected, errMsg)
	}
	second, ok := tu.Generation(context.Background(), "gpu")
	if !ok || second <= first {
		t.Fatalf("reconnect must bump the generation: %d → %d", first, second)
	}
	if _, ok := tu.Generation(context.Background(), "nope"); ok {
		t.Fatal("unknown host has no generation")
	}
	m.Remove("gpu")
	if _, ok := tu.Generation(context.Background(), "gpu"); ok {
		t.Fatal("removed host has no generation")
	}
}

func TestTunnelOpenRefusesUnknownDisconnectedAndLocalHosts(t *testing.T) {
	m, _ := newTestManager(t, true, serveLocalPing(t))
	m.Apply([]hosts.HostCfg{gpuCfg()})
	tu := Tunnel{M: m}
	if _, _, err := tu.Open(context.Background(), "nope", 1); err == nil || !strings.Contains(err.Error(), "unknown host `nope`") {
		t.Fatalf("unknown: %v", err)
	}
	if _, _, err := tu.Open(context.Background(), "gpu", 1); err == nil || !strings.Contains(err.Error(), "is not connected") {
		t.Fatalf("disconnected: %v", err)
	}
	if _, ok := tu.Generation(context.Background(), "gpu"); ok {
		t.Fatal("a disconnected host's generation is unknown")
	}
	m.Reconnect(context.Background(), hosts.LocalHost)
	if _, _, err := tu.Open(context.Background(), hosts.LocalHost, 1); err == nil || !strings.Contains(err.Error(), "only for remote hosts") {
		t.Fatalf("local: %v", err)
	}
	if _, _, err := (Tunnel{}).Open(context.Background(), "gpu", 1); err == nil {
		t.Fatal("a nil manager fails closed")
	}
	if _, ok := (Tunnel{}).Generation(context.Background(), "gpu"); ok {
		t.Fatal("a nil manager fails closed")
	}
}

func TestTunnelCloseOnAnUnknownOrMasterlessHostIsANoop(t *testing.T) {
	m, _ := newTestManager(t, false, serveLocalPing(t))
	log := filepath.Join(t.TempDir(), "ssh.log")
	t.Setenv("AM_MGR_SSH_LOG", log)
	m.Apply([]hosts.HostCfg{gpuCfg()})
	tu := Tunnel{M: m}
	tu.Close(context.Background(), "nope", 1, 2)
	tu.Close(context.Background(), "gpu", 1, 2)
	Tunnel{}.Close(context.Background(), "gpu", 1, 2)
	if got := sshLog(t, log); got != "" {
		t.Fatalf("no ssh -O call expected: %s", got)
	}
}
