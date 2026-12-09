//go:build linux

package hostexec

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"golang.org/x/sys/unix"
)

func openWorkspace(t *testing.T, dir string) *os.File {
	t.Helper()
	f, err := os.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { f.Close() })
	return f
}

func sandboxSpec(t *testing.T, dir, command string, timeout time.Duration, out int) ports.SandboxSpec {
	t.Helper()
	return ports.SandboxSpec{Root: dir, Workspace: openWorkspace(t, dir), Command: command, Timeout: timeout, OutputBytes: out}
}

func requireBwrap(t *testing.T, p *Port) {
	t.Helper()
	dir := t.TempDir()
	if _, err := p.ExecSandboxed(context.Background(), sandboxSpec(t, dir, "true", 10*time.Second, 1024)); err != nil {
		t.Skipf("bubblewrap cannot run here: %v", err)
	}
}

func TestSandboxRunsInWorkspaceWithoutHostPathsOrEscapes(t *testing.T) {
	p := New(Config{})
	dir := t.TempDir()
	outside := filepath.Join(t.TempDir(), "sentinel")
	if err := os.WriteFile(outside, []byte("synthetic"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(dir, "escape")); err != nil {
		t.Fatal(err)
	}
	requireBwrap(t, p)
	res, err := p.ExecSandboxed(context.Background(), sandboxSpec(t, dir,
		"test ! -e /workspace/escape && test ! -e /home && printf synthetic > /workspace/writable && env", 5*time.Second, 4096))
	if err != nil || res.ExitCode != 0 || res.StdoutTruncated {
		t.Fatalf("sandbox run: %+v, %v", res, err)
	}
	for _, line := range strings.Split(strings.TrimSpace(res.Stdout), "\n") {
		key := strings.SplitN(line, "=", 2)[0]
		switch key {
		case "PATH", "HOME", "LANG", "PWD", "SHLVL", "_":
		default:
			t.Fatalf("unexpected environment key %q in sandbox", key)
		}
	}
	got, err := os.ReadFile(filepath.Join(dir, "writable"))
	if err != nil || string(got) != "synthetic" {
		t.Fatalf("workspace write: %q, %v", got, err)
	}
}

func TestSandboxPinnedWorkspaceSurvivesRenameAndReplacement(t *testing.T) {
	p := New(Config{})
	base := t.TempDir()
	workspace := filepath.Join(base, "workspace")
	original := filepath.Join(base, "original")
	if err := os.Mkdir(workspace, 0o755); err != nil {
		t.Fatal(err)
	}
	requireBwrap(t, p)
	spec := sandboxSpec(t, workspace, "printf synthetic > marker", 5*time.Second, 1024)
	if err := os.Rename(workspace, original); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(workspace, 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := p.ExecSandboxed(context.Background(), spec); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(workspace, "marker")); err == nil {
		t.Fatal("replacement directory received the write")
	}
	if _, err := os.Stat(filepath.Join(original, "marker")); err != nil {
		t.Fatalf("pinned directory did not receive the write: %v", err)
	}
}

func TestSandboxTimeoutKillsDescendantsPromptly(t *testing.T) {
	p := New(Config{})
	dir := t.TempDir()
	requireBwrap(t, p)
	start := time.Now()
	_, err := p.ExecSandboxed(context.Background(), sandboxSpec(t, dir, "(sleep 2; printf late > /workspace/late) & sleep 30", 300*time.Millisecond, 1024))
	var pe *ports.PortError
	if !errors.Is(err, context.DeadlineExceeded) || !errors.As(err, &pe) || pe.Kind != ports.PortUnavailable || time.Since(start) > 5*time.Second {
		t.Fatalf("timeout: %v after %v", err, time.Since(start))
	}
	time.Sleep(3 * time.Second)
	if _, err := os.Stat(filepath.Join(dir, "late")); err == nil {
		t.Fatal("descendant survived the timeout")
	}
}

func TestSandboxOutputCapIsFlaggedAndCommandStopped(t *testing.T) {
	p := New(Config{})
	dir := t.TempDir()
	requireBwrap(t, p)
	start := time.Now()
	res, err := p.ExecSandboxed(context.Background(), sandboxSpec(t, dir, "yes x", 5*time.Second, 1024))
	if err == nil || err.Error() != "command output limit exceeded" || !res.StdoutTruncated || time.Since(start) > 4*time.Second {
		t.Fatalf("cap: %+v, %v after %v", res, err, time.Since(start))
	}
}

func TestSandboxDoesNotInheritUnrelatedDescriptors(t *testing.T) {
	p := New(Config{})
	dir := t.TempDir()
	requireBwrap(t, p)
	other := t.TempDir()
	if err := os.WriteFile(filepath.Join(other, "secret"), []byte("synthetic"), 0o600); err != nil {
		t.Fatal(err)
	}
	fd, err := unix.Open(other, unix.O_RDONLY|unix.O_DIRECTORY, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer unix.Close(fd)
	res, err := p.ExecSandboxed(context.Background(), sandboxSpec(t, dir,
		fmt.Sprintf("test ! -e /proc/self/fd/%d && test ! -e /workspace/secret", fd), 5*time.Second, 1024))
	if err != nil || res.ExitCode != 0 {
		t.Fatalf("inherited descriptor %d visible in sandbox: %+v, %v", fd, res, err)
	}
}

func TestSandboxExitStatusAndCancellation(t *testing.T) {
	p := New(Config{})
	dir := t.TempDir()
	requireBwrap(t, p)
	res, err := p.ExecSandboxed(context.Background(), sandboxSpec(t, dir, "echo bye; exit 3", 5*time.Second, 1024))
	if err != nil || res.ExitCode != 3 || res.Stdout != "bye\n" {
		t.Fatalf("exit status: %+v, %v", res, err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	time.AfterFunc(200*time.Millisecond, cancel)
	_, err = p.ExecSandboxed(ctx, sandboxSpec(t, dir, "sleep 30", 10*time.Second, 1024))
	var pe *ports.PortError
	if !errors.Is(err, context.Canceled) || !errors.As(err, &pe) || pe.Kind != ports.PortUnavailable {
		t.Fatalf("cancel: %v", err)
	}
}

func TestSandboxRejectsLimitsOutsideRustBounds(t *testing.T) {
	p := New(Config{})
	dir := t.TempDir()
	cases := []struct {
		name    string
		timeout time.Duration
		out     int
	}{
		{"zero timeout", 0, 1024},
		{"timeout over 300s", 301 * time.Second, 1024},
		{"zero output", time.Second, 0},
		{"output over 1 MiB", time.Second, 1024*1024 + 1},
	}
	for _, c := range cases {
		_, err := p.ExecSandboxed(context.Background(), sandboxSpec(t, dir, "true", c.timeout, c.out))
		var pe *ports.PortError
		if !errors.As(err, &pe) || pe.Kind != ports.PortInvalidInput || pe.Message != "invalid command limits" {
			t.Fatalf("%s: %v", c.name, err)
		}
	}
}

func TestSandboxRefusesMissingWorkspaceDescriptor(t *testing.T) {
	p := New(Config{})
	_, err := p.ExecSandboxed(context.Background(), ports.SandboxSpec{Root: t.TempDir(), Command: "true", Timeout: time.Second, OutputBytes: 1024})
	if err == nil || err.Error() != "worktree descriptor unavailable" {
		t.Fatalf("nil workspace: %v", err)
	}
}
