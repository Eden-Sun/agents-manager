//go:build unix

package hostexec

import (
	"bytes"
	"context"
	"errors"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/hosts"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/localfs"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

const fakeSSHOK = `#!/bin/sh
printf '%s\n' "$@" > "$ARGV_LOG"
for a; do last=$a; done
if [ "$last" = "-s" ]; then exec /bin/sh -s; fi
eval "$last"
`

const fakeSSHRefused = `#!/bin/sh
echo "Permission denied (publickey)." >&2
exit 255
`

const fakeSSHSleep = `#!/bin/sh
sleep 30
`

type harness struct {
	p       *Port
	argvLog string
}

func writeFakeSSH(t *testing.T, body string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "fake-sshd")
	if err := os.WriteFile(path, []byte(body), 0o700); err != nil {
		t.Fatal(err)
	}
	return path
}

func newHarness(t *testing.T, sshBin string, tune func(*Config)) harness {
	t.Helper()
	argvLog := filepath.Join(t.TempDir(), "argv")
	t.Setenv("ARGV_LOG", argvLog)
	cfg := Config{
		Local:     localfs.New(),
		SSHBinary: sshBin,
		Resolve: func(host ports.HostID) (HostEntry, bool) {
			if host != "gpu" {
				return HostEntry{}, false
			}
			return HostEntry{Generation: 7, Cfg: hosts.HostCfg{Name: "gpu", SSH: "user@gpu", SSHPort: 2222, SSHOpts: []string{"-o", "StrictHostKeyChecking=no"}}}, true
		},
	}
	if tune != nil {
		tune(&cfg)
	}
	return harness{p: New(cfg), argvLog: argvLog}
}

func gpuFence() ports.HostFence   { return ports.HostFence{HostID: "gpu", Generation: 7} }
func localFence() ports.HostFence { return ports.HostFence{HostID: LocalHost} }

func portKind(err error) ports.PortErrorKind {
	var pe *ports.PortError
	if errors.As(err, &pe) {
		return pe.Kind
	}
	return ""
}

func argvLogged(t *testing.T, h harness) []string {
	t.Helper()
	raw, err := os.ReadFile(h.argvLog)
	if err != nil {
		t.Fatalf("ssh was not invoked: %v", err)
	}
	return strings.Split(strings.TrimSuffix(string(raw), "\n"), "\n")
}

func TestLocalExecReturnsOutputAndExitCode(t *testing.T) {
	h := newHarness(t, writeFakeSSH(t, fakeSSHOK), nil)
	res, err := h.p.Exec(context.Background(), localFence(), "printf out; printf err >&2; exit 3", nil)
	if err != nil {
		t.Fatal(err)
	}
	if res.Stdout != "out" || res.Stderr != "err" || res.ExitCode != 3 {
		t.Fatalf("res = %+v", res)
	}
}

func TestStdoutIsRawBytesNotUTF8Converted(t *testing.T) {
	h := newHarness(t, writeFakeSSH(t, fakeSSHOK), nil)
	res, err := h.p.Exec(context.Background(), localFence(), `printf '\377'`, nil)
	if err != nil || res.Stdout != "\xff" {
		t.Fatalf("res = %q, %v; want raw 0xff", res.Stdout, err)
	}
}

func TestLocalExecPassesStdin(t *testing.T) {
	h := newHarness(t, writeFakeSSH(t, fakeSSHOK), nil)
	res, err := h.p.Exec(context.Background(), localFence(), "cat", []byte("hi"))
	if err != nil || res.Stdout != "hi" {
		t.Fatalf("res = %+v, err = %v", res, err)
	}
}

func TestNonZeroExitWithStdinIsResultNotError(t *testing.T) {
	h := newHarness(t, writeFakeSSH(t, fakeSSHOK), nil)
	res, err := h.p.Exec(context.Background(), localFence(), "cat >/dev/null; exit 3", []byte("data"))
	if err != nil || res.ExitCode != 3 {
		t.Fatalf("res = %+v, err = %v; want exit 3 without error", res, err)
	}
}

func TestEarlyStdinCloseWithExitZeroIsFailure(t *testing.T) {
	h := newHarness(t, writeFakeSSH(t, fakeSSHOK), nil)
	big := bytes.Repeat([]byte("x"), 1<<20)
	res, err := h.p.Exec(context.Background(), localFence(), "head -c 1 >/dev/null", big)
	if portKind(err) != ports.PortFailed || res.ExitCode != 0 {
		t.Fatalf("res = %+v, err = %v; want PortFailed with exit 0", res, err)
	}
}

func TestStderrCapTruncatesAndFlags(t *testing.T) {
	h := newHarness(t, writeFakeSSH(t, fakeSSHOK), func(c *Config) { c.MaxOutput = 4 })
	res, err := h.p.Exec(context.Background(), localFence(), "head -c 50 /dev/zero >&2", nil)
	if err != nil || len(res.Stderr) != 4 || !res.StderrTruncated {
		t.Fatalf("res = len %d truncated %v err %v", len(res.Stderr), res.StderrTruncated, err)
	}
}

func TestStdoutCapTruncatesAndFlags(t *testing.T) {
	h := newHarness(t, writeFakeSSH(t, fakeSSHOK), func(c *Config) { c.MaxOutput = 8 })
	res, err := h.p.Exec(context.Background(), localFence(), "head -c 100 /dev/zero | tr '\\0' x", nil)
	if err != nil || len(res.Stdout) != 8 || !res.StdoutTruncated || res.ExitCode != 0 {
		t.Fatalf("res = len %d truncated %v exit %d err %v", len(res.Stdout), res.StdoutTruncated, res.ExitCode, err)
	}
}

func TestLocalExecTimeoutKillsGroupEvenWhenGrandchildHoldsPipes(t *testing.T) {
	h := newHarness(t, writeFakeSSH(t, fakeSSHOK), func(c *Config) {
		c.DefaultTimeout = 300 * time.Millisecond
		c.DrainTimeout = 200 * time.Millisecond
	})
	start := time.Now()
	_, err := h.p.Exec(context.Background(), localFence(), "sleep 30 & wait", nil)
	if elapsed := time.Since(start); elapsed > 5*time.Second {
		t.Fatalf("timeout did not bound the call: %v", elapsed)
	}
	if !errors.Is(err, context.DeadlineExceeded) || portKind(err) != ports.PortUnavailable {
		t.Fatalf("err = %v, want PortUnavailable wrapping DeadlineExceeded", err)
	}
}

func TestEscapedGrandchildHoldingPipeIsBoundedAndKeepsPartialOutput(t *testing.T) {
	if _, err := exec.LookPath("setsid"); err != nil {
		t.Skip("setsid not available")
	}
	pidFile := filepath.Join(t.TempDir(), "pid")
	t.Setenv("PIDF", pidFile)
	t.Cleanup(func() {
		raw, err := os.ReadFile(pidFile)
		if err != nil {
			return
		}
		if pid, perr := strconv.Atoi(strings.TrimSpace(string(raw))); perr == nil && pid > 1 {
			_ = syscall.Kill(pid, syscall.SIGKILL)
		}
	})
	h := newHarness(t, writeFakeSSH(t, fakeSSHOK), func(c *Config) {
		c.DefaultTimeout = time.Second
		c.DrainTimeout = 200 * time.Millisecond
	})
	script := `setsid sh -c 'echo $$ > "$PIDF"; exec sleep 30' & printf partial; wait`
	start := time.Now()
	res, err := h.p.Exec(context.Background(), localFence(), script, nil)
	elapsed := time.Since(start)
	if elapsed > time.Second+200*time.Millisecond+2*time.Second {
		t.Fatalf("returned after %v; must be within timeout plus drain bound", elapsed)
	}
	if portKind(err) != ports.PortUnavailable || !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("err = %v, want timeout", err)
	}
	if !strings.Contains(res.Stdout, "partial") {
		t.Fatalf("partial output lost on timeout: %q", res.Stdout)
	}
}

func TestLocalExecCancelIsReportedAsCanceled(t *testing.T) {
	h := newHarness(t, writeFakeSSH(t, fakeSSHOK), nil)
	ctx, cancel := context.WithCancel(context.Background())
	time.AfterFunc(200*time.Millisecond, cancel)
	start := time.Now()
	_, err := h.p.Exec(ctx, localFence(), "sleep 30", nil)
	if !errors.Is(err, context.Canceled) || time.Since(start) > 5*time.Second {
		t.Fatalf("err = %v after %v, want prompt context.Canceled", err, time.Since(start))
	}
}

func TestCallerDeadlineAndBudgetShorterWins(t *testing.T) {
	h := newHarness(t, writeFakeSSH(t, fakeSSHOK), func(c *Config) { c.DefaultTimeout = 10 * time.Second })
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	start := time.Now()
	_, err := h.p.Exec(ctx, localFence(), "sleep 30", nil)
	if !errors.Is(err, context.DeadlineExceeded) || time.Since(start) > 5*time.Second {
		t.Fatalf("caller deadline ignored: %v after %v", err, time.Since(start))
	}

	h2 := newHarness(t, writeFakeSSH(t, fakeSSHOK), func(c *Config) { c.DefaultTimeout = 200 * time.Millisecond })
	long, cancel2 := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel2()
	start = time.Now()
	_, err = h2.p.Exec(long, localFence(), "sleep 30", nil)
	if !errors.Is(err, context.DeadlineExceeded) || time.Since(start) > 5*time.Second {
		t.Fatalf("port budget ignored under long caller deadline: %v after %v", err, time.Since(start))
	}
}

func TestPutTimeoutBoundsRemotePrivateWrite(t *testing.T) {
	h := newHarness(t, writeFakeSSH(t, fakeSSHSleep), func(c *Config) { c.PutTimeout = 200 * time.Millisecond })
	start := time.Now()
	err := h.p.WritePrivateFile(context.Background(), gpuFence(), "/tmp/x", []byte("v"), 0o600)
	if portKind(err) != ports.PortUnavailable || time.Since(start) > 5*time.Second {
		t.Fatalf("put not bounded: %v after %v", err, time.Since(start))
	}
}

func TestUnknownHostIsNotFound(t *testing.T) {
	h := newHarness(t, writeFakeSSH(t, fakeSSHOK), nil)
	_, err := h.p.Exec(context.Background(), ports.HostFence{HostID: "nope"}, "true", nil)
	if portKind(err) != ports.PortNotFound {
		t.Fatalf("err = %v, want PortNotFound", err)
	}
}

func TestRemoteWithoutDataRunsShellSReadingScriptOnStdin(t *testing.T) {
	h := newHarness(t, writeFakeSSH(t, fakeSSHOK), nil)
	res, err := h.p.Exec(context.Background(), gpuFence(), "echo remote-ok", nil)
	if err != nil || res.Stdout != "remote-ok\n" {
		t.Fatalf("res = %+v, err = %v", res, err)
	}
	argv := argvLogged(t, h)
	want := []string{"-o", "BatchMode=yes", "-o", "ServerAliveInterval=15", "-o", "ServerAliveCountMax=3", "-p", "2222", "-o", "StrictHostKeyChecking=no", "-o", "ConnectTimeout=15", "user@gpu", "/bin/sh", "-s"}
	if strings.Join(argv, "\x00") != strings.Join(want, "\x00") {
		t.Fatalf("argv = %q\nwant  %q", argv, want)
	}
}

func TestRemoteWithDataUsesArgvScriptAndStdin(t *testing.T) {
	h := newHarness(t, writeFakeSSH(t, fakeSSHOK), nil)
	res, err := h.p.Exec(context.Background(), gpuFence(), "cat", []byte("payload"))
	if err != nil || res.Stdout != "payload" {
		t.Fatalf("res = %+v, err = %v", res, err)
	}
	argv := argvLogged(t, h)
	if argv[len(argv)-1] != "/bin/sh -c 'cat'" {
		t.Fatalf("remote argv = %q, want quoted /bin/sh -c", argv[len(argv)-1])
	}
}

func TestSSHTransportFailureIsUnavailable(t *testing.T) {
	h := newHarness(t, writeFakeSSH(t, fakeSSHRefused), nil)
	_, err := h.p.Exec(context.Background(), gpuFence(), "true", nil)
	if portKind(err) != ports.PortUnavailable || !strings.Contains(err.Error(), "Permission denied") {
		t.Fatalf("err = %v, want PortUnavailable with ssh stderr", err)
	}
}

func TestStaleGenerationIsRefusedBeforeAnyProcessRuns(t *testing.T) {
	h := newHarness(t, writeFakeSSH(t, fakeSSHOK), nil)
	old := ports.HostFence{HostID: "gpu", Generation: 6}
	if _, err := h.p.Exec(context.Background(), old, "true", nil); portKind(err) != ports.PortConflict {
		t.Fatalf("remote stale fence err = %v, want PortConflict", err)
	}
	if _, err := os.Stat(h.argvLog); err == nil {
		t.Fatal("stale fence reached ssh")
	}
	marker := filepath.Join(t.TempDir(), "ran")
	h2 := newHarness(t, writeFakeSSH(t, fakeSSHOK), func(c *Config) { c.LocalGeneration = 5 })
	if _, err := h2.p.Exec(context.Background(), ports.HostFence{HostID: LocalHost, Generation: 4}, "touch "+marker, nil); portKind(err) != ports.PortConflict {
		t.Fatalf("local stale fence err = %v, want PortConflict", err)
	}
	if _, err := os.Stat(marker); err == nil {
		t.Fatal("stale local fence ran a command")
	}
}

func TestSSHTargetAndOptsAreValidatedBeforeRun(t *testing.T) {
	cases := []struct {
		name string
		cfg  hosts.HostCfg
	}{
		{"dash target", hosts.HostCfg{SSH: "-oProxyCommand=touch /tmp/pwned"}},
		{"proxy command opt", hosts.HostCfg{SSH: "gpu", SSHOpts: []string{"-o", "ProxyCommand=x"}}},
		{"port flag in opts", hosts.HostCfg{SSH: "gpu", SSHOpts: []string{"-p", "9"}}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			h := newHarness(t, writeFakeSSH(t, fakeSSHOK), func(cfg *Config) {
				cfg.Resolve = func(string) (HostEntry, bool) { return HostEntry{Generation: 1, Cfg: c.cfg}, true }
			})
			_, err := h.p.Exec(context.Background(), ports.HostFence{HostID: "gpu", Generation: 1}, "true", nil)
			if portKind(err) != ports.PortInvalidInput {
				t.Fatalf("err = %v, want PortInvalidInput", err)
			}
			if _, statErr := os.Stat(h.argvLog); statErr == nil {
				t.Fatal("invalid config reached ssh")
			}
		})
	}
}

func TestLocalPrivateFileRoundTripRefusesDirAndNotFound(t *testing.T) {
	h := newHarness(t, writeFakeSSH(t, fakeSSHOK), nil)
	dir := t.TempDir()
	path := filepath.Join(dir, "secret")
	if err := h.p.WritePrivateFile(context.Background(), localFence(), path, []byte("token"), 0o644); err != nil {
		t.Fatal(err)
	}
	st, err := os.Stat(path)
	if err != nil || st.Mode().Perm() != 0o600 {
		t.Fatalf("stat = %v, %v; want owner-only", st, err)
	}
	got, err := h.p.ReadFile(context.Background(), localFence(), path, 64)
	if err != nil || string(got) != "token" {
		t.Fatalf("read = %q, %v", got, err)
	}
	if err := h.p.WritePrivateFile(context.Background(), localFence(), dir, []byte("x"), 0o600); portKind(err) != ports.PortInvalidInput {
		t.Fatalf("writing over a directory err = %v, want PortInvalidInput", err)
	}
	if _, err := h.p.ReadFile(context.Background(), localFence(), filepath.Join(dir, "absent"), 8); portKind(err) != ports.PortNotFound || !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("missing local read err = %v", err)
	}
}

func TestReadFileRequiresBoundedMaxBytes(t *testing.T) {
	h := newHarness(t, writeFakeSSH(t, fakeSSHOK), func(c *Config) { c.MaxOutput = 16 })
	for _, n := range []int64{0, -1, 17} {
		if _, err := h.p.ReadFile(context.Background(), gpuFence(), "/etc/hostname", n); portKind(err) != ports.PortInvalidInput {
			t.Fatalf("maxBytes=%d err = %v, want PortInvalidInput", n, err)
		}
	}
}

func TestRemotePrivateWriteRefusesDirectoryTargetWithoutTouchingIt(t *testing.T) {
	h := newHarness(t, writeFakeSSH(t, fakeSSHOK), nil)
	dir := filepath.Join(t.TempDir(), "target")
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	err := h.p.WritePrivateFile(context.Background(), gpuFence(), dir, []byte("payload"), 0o600)
	if portKind(err) != ports.PortFailed || !strings.Contains(err.Error(), "not a regular file") {
		t.Fatalf("err = %v, want refusal", err)
	}
	st, statErr := os.Stat(dir)
	if statErr != nil || st.Mode().Perm() != 0o755 {
		t.Fatalf("directory mode changed to %v (%v)", st, statErr)
	}
	entries, _ := os.ReadDir(dir)
	if len(entries) != 0 {
		t.Fatalf("payload moved into directory: %d entries", len(entries))
	}
}

func TestRemotePrivateWriteRefusesSymlinkTarget(t *testing.T) {
	h := newHarness(t, writeFakeSSH(t, fakeSSHOK), nil)
	dir := t.TempDir()
	victim := filepath.Join(dir, "victim")
	if err := os.WriteFile(victim, []byte("keep"), 0o644); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, "link")
	if err := os.Symlink(victim, link); err != nil {
		t.Fatal(err)
	}
	if err := h.p.WritePrivateFile(context.Background(), gpuFence(), link, []byte("payload"), 0o600); err == nil {
		t.Fatal("symlink target accepted")
	}
	if b, _ := os.ReadFile(victim); string(b) != "keep" {
		t.Fatalf("symlink victim changed: %q", b)
	}
}

func TestRemotePrivateWriteSucceedsOwnerOnlyAndReplaces(t *testing.T) {
	h := newHarness(t, writeFakeSSH(t, fakeSSHOK), nil)
	dir := t.TempDir()
	path := filepath.Join(dir, "sub", "secret")
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("old"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := h.p.WritePrivateFile(context.Background(), gpuFence(), path, []byte("remote-token"), 0o644); err != nil {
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
	entries, _ := os.ReadDir(filepath.Dir(path))
	if len(entries) != 1 {
		t.Fatalf("temp files left behind: %d entries", len(entries))
	}
	read, err := h.p.ReadFile(context.Background(), gpuFence(), path, 6)
	if err != nil || string(read) != "remote" {
		t.Fatalf("remote bounded read = %q, %v", read, err)
	}
	if _, err := h.p.ReadFile(context.Background(), gpuFence(), filepath.Join(dir, "absent"), 8); portKind(err) != ports.PortNotFound {
		t.Fatalf("remote missing read err = %v, want PortNotFound", err)
	}
}

func TestRemotePrivateWriteRejectsRelativeAndNewlinePaths(t *testing.T) {
	h := newHarness(t, writeFakeSSH(t, fakeSSHOK), nil)
	for _, p := range []string{"relative/x", "/tmp/a\nb"} {
		if err := h.p.WritePrivateFile(context.Background(), gpuFence(), p, []byte("v"), 0o600); portKind(err) != ports.PortInvalidInput {
			t.Fatalf("path %q err = %v, want PortInvalidInput", p, err)
		}
	}
}

const lateTailScript = `printf head; printf ehead >&2; (sleep 1.5; printf tail; printf etail >&2) & exit 0`

func TestDrainAfterCleanExitIsBoundedByBudgetAndKeepsReadOutput(t *testing.T) {
	h := newHarness(t, writeFakeSSH(t, fakeSSHOK), func(c *Config) { c.DefaultTimeout = 250 * time.Millisecond })
	start := time.Now()
	res, err := h.p.Exec(context.Background(), localFence(), lateTailScript, nil)
	if portKind(err) != ports.PortUnavailable || !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("res = %+v, err = %v; want timeout", res, err)
	}
	if elapsed := time.Since(start); elapsed >= time.Second {
		t.Fatalf("returned after %v; budget is 250ms", elapsed)
	}
	if res.Stdout != "head" || res.Stderr != "ehead" {
		t.Fatalf("read output lost: %+v", res)
	}
}

func TestSuccessWaitsForEOFPastDrainTimeout(t *testing.T) {
	h := newHarness(t, writeFakeSSH(t, fakeSSHOK), func(c *Config) {
		c.DefaultTimeout = 3 * time.Second
		c.DrainTimeout = 100 * time.Millisecond
	})
	res, err := h.p.Exec(context.Background(), localFence(), lateTailScript, nil)
	if err != nil || res.Stdout != "headtail" || res.Stderr != "eheadetail" || res.StdoutTruncated || res.StderrTruncated {
		t.Fatalf("res = %+v, err = %v; want complete output", res, err)
	}
}

func TestCancelDuringDrainIsReportedAsCanceled(t *testing.T) {
	h := newHarness(t, writeFakeSSH(t, fakeSSHOK), nil)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	time.AfterFunc(300*time.Millisecond, cancel)
	start := time.Now()
	res, err := h.p.Exec(ctx, localFence(), lateTailScript, nil)
	if !errors.Is(err, context.Canceled) || portKind(err) != ports.PortUnavailable {
		t.Fatalf("res = %+v, err = %v; want canceled", res, err)
	}
	if elapsed := time.Since(start); elapsed >= 1200*time.Millisecond || res.Stdout != "head" {
		t.Fatalf("after %v res = %+v", elapsed, res)
	}
}

func TestRemotePrivateWriteSupportsReadOnlyMode(t *testing.T) {
	h := newHarness(t, writeFakeSSH(t, fakeSSHOK), nil)
	dir := t.TempDir()
	path := filepath.Join(dir, "secret")
	for _, body := range []string{"first", "second"} {
		if err := h.p.WritePrivateFile(context.Background(), gpuFence(), path, []byte(body), 0o400); err != nil {
			t.Fatal(err)
		}
		st, err := os.Stat(path)
		if err != nil || st.Mode().Perm() != 0o400 {
			t.Fatalf("stat = %v, %v; want 0400", st, err)
		}
		if got, err := os.ReadFile(path); err != nil || string(got) != body {
			t.Fatalf("content = %q, %v", got, err)
		}
	}
	if entries, _ := os.ReadDir(dir); len(entries) != 1 {
		t.Fatalf("temp files left behind: %d entries", len(entries))
	}
}

func TestPerCallExecBudgetOverridesPortDefault(t *testing.T) {
	h := newHarness(t, writeFakeSSH(t, fakeSSHOK), func(c *Config) { c.DefaultTimeout = 200 * time.Millisecond })
	ctx := ports.WithExecBudget(context.Background(), 5*time.Second)
	res, err := h.p.Exec(ctx, localFence(), "sleep 0.5; echo done", nil)
	if err != nil || strings.TrimSpace(res.Stdout) != "done" {
		t.Fatalf("per-call budget not applied: %q, %v", res.Stdout, err)
	}
	start := time.Now()
	_, err = h.p.Exec(context.Background(), localFence(), "sleep 30", nil)
	if !errors.Is(err, context.DeadlineExceeded) || time.Since(start) > 5*time.Second {
		t.Fatalf("port default must still apply without a per-call budget: %v", err)
	}
}
