//go:build linux

package hostexec

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func probeScript(t *testing.T, body string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "probe")
	if err := os.WriteFile(path, []byte("#!/bin/sh\n"+body+"\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestUserNamespaceProbeRunsTheRustArgvWithAnEmptyEnvironment(t *testing.T) {
	t.Setenv("AM_PROBE_LEAK", "leak")
	out := filepath.Join(t.TempDir(), "seen")
	bin := probeScript(t, `{ printf '%s\n' "$@"; /usr/bin/env; } > `+out)
	if !probeUserNamespace(context.Background(), bin, 5*time.Second) {
		t.Fatal("probe failed")
	}
	raw, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	seen := string(raw)
	if !strings.HasPrefix(seen, "--unshare-user\n--ro-bind\n/\n/\n/usr/bin/true\n") {
		t.Fatalf("argv = %q", seen)
	}
	if strings.Contains(seen, "AM_PROBE_LEAK") || strings.Contains(seen, "HOME=") {
		t.Fatalf("environment leaked: %q", seen)
	}
}

func TestUserNamespaceProbeIsFalseOnFailureMissingBinaryAndTimeout(t *testing.T) {
	ctx := context.Background()
	if probeUserNamespace(ctx, probeScript(t, "exit 1"), 5*time.Second) {
		t.Fatal("non-zero exit accepted")
	}
	if probeUserNamespace(ctx, filepath.Join(t.TempDir(), "absent"), 5*time.Second) {
		t.Fatal("missing binary accepted")
	}
	start := time.Now()
	if probeUserNamespace(ctx, probeScript(t, "exec /bin/sleep 30"), 100*time.Millisecond) {
		t.Fatal("timeout accepted")
	}
	if time.Since(start) > 5*time.Second {
		t.Fatalf("probe did not stop at its deadline: %v", time.Since(start))
	}
	done, cancel := context.WithCancel(ctx)
	cancel()
	if probeUserNamespace(done, probeScript(t, "exit 0"), 5*time.Second) {
		t.Fatal("cancelled probe accepted")
	}
}

func TestSandboxInstalledMatchesTheBwrapFile(t *testing.T) {
	st, err := os.Stat(bwrapPath)
	want := err == nil && st.Mode().IsRegular() && st.Mode().Perm()&0o111 != 0
	if got := New(Config{}).SandboxInstalled(); got != want {
		t.Fatalf("SandboxInstalled = %v, want %v", got, want)
	}
}

func TestSandboxProbeMatchesTheRustSource(t *testing.T) {
	raw, err := os.ReadFile("../../../daemon/src/api_bot/runtime.rs")
	if err != nil {
		t.Fatal(err)
	}
	for _, part := range []string{
		`std::fs::metadata("/usr/bin/bwrap").is_ok_and(|m| m.is_file() && m.permissions().mode() & 0o111 != 0)`,
		`tokio::process::Command::new("/usr/bin/bwrap")`,
		`cmd.args(["--unshare-user", "--ro-bind", "/", "/", "/usr/bin/true"]).env_clear()`,
		`tokio::time::timeout(Duration::from_secs(5), child.wait())`,
	} {
		if !strings.Contains(string(raw), part) {
			t.Errorf("Rust sandbox probe drifted: %s", part)
		}
	}
	if sandboxProbeTimeout != 5*time.Second || bwrapPath != "/usr/bin/bwrap" {
		t.Fatal("Go probe constants drifted")
	}
}
