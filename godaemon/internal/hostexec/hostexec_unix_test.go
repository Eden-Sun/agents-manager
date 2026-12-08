//go:build unix

package hostexec

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/hosts"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/localfs"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

const fakeSSHOK = `#!/bin/sh
printf '%s\n' "$@" > "$ARGV_LOG"
for a; do last=$a; done
eval "$last"
`

const fakeSSHRefused = `#!/bin/sh
echo "Permission denied (publickey)." >&2
exit 255
`

func writeFakeSSH(t *testing.T, body string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "ssh")
	if err := os.WriteFile(path, []byte(body), 0o700); err != nil {
		t.Fatal(err)
	}
	return path
}

func newTestPort(t *testing.T, sshBin string, maxOutput int64) *Port {
	t.Helper()
	argvLog := filepath.Join(t.TempDir(), "argv")
	t.Setenv("ARGV_LOG", argvLog)
	resolve := func(host ports.HostID) (hosts.HostCfg, bool) {
		if host != "gpu" {
			return hosts.HostCfg{}, false
		}
		return hosts.HostCfg{Name: "gpu", SSH: "user@gpu", SSHPort: 2222, SSHOpts: []string{"-o", "StrictHostKeyChecking=no"}}, true
	}
	return New(Config{Local: localfs.New(), Resolve: resolve, SSHBinary: sshBin, MaxOutput: maxOutput})
}

func localFence() ports.HostFence { return ports.HostFence{HostID: LocalHost} }
func gpuFence() ports.HostFence   { return ports.HostFence{HostID: "gpu"} }

func portKind(err error) ports.PortErrorKind {
	var pe *ports.PortError
	if errors.As(err, &pe) {
		return pe.Kind
	}
	return ""
}

func TestLocalExecReturnsOutputAndExitCode(t *testing.T) {
	p := newTestPort(t, writeFakeSSH(t, fakeSSHOK), 0)
	res, err := p.Exec(context.Background(), localFence(), "printf out; printf err >&2; exit 3", nil)
	if err != nil {
		t.Fatal(err)
	}
	if res.Stdout != "out" || res.Stderr != "err" || res.ExitCode != 3 {
		t.Fatalf("res = %+v", res)
	}
}

func TestLocalExecPassesStdin(t *testing.T) {
	p := newTestPort(t, writeFakeSSH(t, fakeSSHOK), 0)
	res, err := p.Exec(context.Background(), localFence(), "cat", []byte("hi"))
	if err != nil || res.Stdout != "hi" {
		t.Fatalf("res = %+v, err = %v", res, err)
	}
}

func TestLocalExecTimeoutKillsGroupEvenWhenGrandchildHoldsPipes(t *testing.T) {
	p := newTestPort(t, writeFakeSSH(t, fakeSSHOK), 0)
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	start := time.Now()
	_, err := p.Exec(ctx, localFence(), "sleep 30 & wait", nil)
	if elapsed := time.Since(start); elapsed > 10*time.Second {
		t.Fatalf("timeout did not bound the call: %v", elapsed)
	}
	if !errors.Is(err, context.DeadlineExceeded) || portKind(err) != ports.PortUnavailable {
		t.Fatalf("err = %v, want PortUnavailable wrapping DeadlineExceeded", err)
	}
}

func TestLocalExecCancelIsReportedAsCanceled(t *testing.T) {
	p := newTestPort(t, writeFakeSSH(t, fakeSSHOK), 0)
	ctx, cancel := context.WithCancel(context.Background())
	time.AfterFunc(200*time.Millisecond, cancel)
	_, err := p.Exec(ctx, localFence(), "sleep 30", nil)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
}

func TestExecAlreadyCanceledNeverStarts(t *testing.T) {
	p := newTestPort(t, writeFakeSSH(t, fakeSSHOK), 0)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := p.Exec(ctx, localFence(), "touch should-not-exist", nil)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
}

func TestOutputCapTruncatesAndFlags(t *testing.T) {
	p := newTestPort(t, writeFakeSSH(t, fakeSSHOK), 8)
	res, err := p.Exec(context.Background(), localFence(), "head -c 100 /dev/zero | tr '\\0' x", nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Stdout) != 8 || !res.StdoutTruncated || res.ExitCode != 0 {
		t.Fatalf("res = len %d truncated %v exit %d", len(res.Stdout), res.StdoutTruncated, res.ExitCode)
	}
}

func TestUnknownHostIsNotFound(t *testing.T) {
	p := newTestPort(t, writeFakeSSH(t, fakeSSHOK), 0)
	_, err := p.Exec(context.Background(), ports.HostFence{HostID: "nope"}, "true", nil)
	if portKind(err) != ports.PortNotFound {
		t.Fatalf("err = %v, want PortNotFound", err)
	}
}

func TestSSHArgvCarriesPortOptsAndQuotedRemoteCommand(t *testing.T) {
	bin := writeFakeSSH(t, fakeSSHOK)
	p := newTestPort(t, bin, 0)
	res, err := p.Exec(context.Background(), gpuFence(), "echo remote-ok", nil)
	if err != nil || res.Stdout != "remote-ok\n" {
		t.Fatalf("res = %+v, err = %v", res, err)
	}
	raw, err := os.ReadFile(os.Getenv("ARGV_LOG"))
	if err != nil {
		t.Fatal(err)
	}
	argv := strings.Split(strings.TrimSpace(string(raw)), "\n")
	want := []string{"-o", "BatchMode=yes", "-o", "ServerAliveInterval=15", "-o", "ServerAliveCountMax=3", "-p", "2222", "-o", "StrictHostKeyChecking=no", "-o", "ConnectTimeout=15", "user@gpu", "/bin/sh -c 'echo remote-ok'"}
	if strings.Join(argv, "\x00") != strings.Join(want, "\x00") {
		t.Fatalf("argv = %q\nwant  %q", argv, want)
	}
}

func TestSSHTransportFailureIsUnavailable(t *testing.T) {
	p := newTestPort(t, writeFakeSSH(t, fakeSSHRefused), 0)
	_, err := p.Exec(context.Background(), gpuFence(), "true", nil)
	if portKind(err) != ports.PortUnavailable || !strings.Contains(err.Error(), "Permission denied") {
		t.Fatalf("err = %v, want PortUnavailable with ssh stderr", err)
	}
}

func TestLocalPrivateFileRoundTripAndNotFound(t *testing.T) {
	p := newTestPort(t, writeFakeSSH(t, fakeSSHOK), 0)
	path := filepath.Join(t.TempDir(), "secret")
	if err := p.WritePrivateFile(context.Background(), localFence(), path, []byte("token"), 0o644); err != nil {
		t.Fatal(err)
	}
	st, err := os.Stat(path)
	if err != nil || st.Mode().Perm() != 0o600 {
		t.Fatalf("stat = %v, %v; want owner-only", st, err)
	}
	got, err := p.ReadFile(context.Background(), localFence(), path, 0)
	if err != nil || string(got) != "token" {
		t.Fatalf("read = %q, %v", got, err)
	}
	_, err = p.ReadFile(context.Background(), localFence(), filepath.Join(t.TempDir(), "absent"), 0)
	if portKind(err) != ports.PortNotFound || !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("missing local read err = %v", err)
	}
}

func TestRemotePrivateFileWritesOwnerOnlyThroughShellScript(t *testing.T) {
	p := newTestPort(t, writeFakeSSH(t, fakeSSHOK), 0)
	path := filepath.Join(t.TempDir(), "sub", "secret")
	if err := p.WritePrivateFile(context.Background(), gpuFence(), path, []byte("remote-token"), 0o644); err != nil {
		t.Fatal(err)
	}
	st, err := os.Stat(path)
	if err != nil || st.Mode().Perm() != 0o600 {
		t.Fatalf("stat = %v, %v; want 0600", st, err)
	}
	got, err := os.ReadFile(path)
	if err != nil || string(got) != "remote-token" {
		t.Fatalf("content = %q, %v", got, err)
	}
	read, err := p.ReadFile(context.Background(), gpuFence(), path, 6)
	if err != nil || string(read) != "remote" {
		t.Fatalf("remote read capped = %q, %v", read, err)
	}
	_, err = p.ReadFile(context.Background(), gpuFence(), filepath.Join(t.TempDir(), "absent"), 0)
	if portKind(err) != ports.PortNotFound {
		t.Fatalf("remote missing read err = %v, want PortNotFound", err)
	}
}
