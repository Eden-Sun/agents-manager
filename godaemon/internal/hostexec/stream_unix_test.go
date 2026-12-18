//go:build unix

package hostexec

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/hosts"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

func alive(pid int) bool { return syscall.Kill(pid, 0) == nil }

func readPid(t *testing.T, path string) int {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if b, err := os.ReadFile(path); err == nil && bytes.HasSuffix(b, []byte("\n")) {
			pid, err := strconv.Atoi(strings.TrimSpace(string(b)))
			if err != nil || pid <= 1 {
				t.Fatalf("pid file %s holds %q, not a process id: %v", path, b, err)
			}
			return pid
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("pid file %s never written", path)
	return 0
}

var killPid = func(pid int) { _ = syscall.Kill(pid, syscall.SIGKILL) }

type pidGuard struct {
	pid  int
	gone atomic.Bool
}

func killOnCleanup(t *testing.T, pid int) *pidGuard {
	t.Helper()
	if pid <= 1 {
		t.Fatalf("refusing to signal pid %d", pid)
	}
	g := &pidGuard{pid: pid}
	t.Cleanup(func() {
		if !g.gone.Load() {
			killPid(pid)
		}
	})
	return g
}

func (g *pidGuard) waitDead(t *testing.T) {
	t.Helper()
	waitDead(t, g.pid)
	g.gone.Store(true)
}

func waitDead(t *testing.T, pid int) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if !alive(pid) {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("remote process %d still running", pid)
}

type readResult struct {
	n   int
	err error
}

func blockedRead(s *Stream) chan readResult {
	ch := make(chan readResult, 1)
	go func() {
		n, err := s.Read(make([]byte, 64))
		ch <- readResult{n, err}
	}()
	return ch
}

func awaitRead(t *testing.T, ch chan readResult) readResult {
	t.Helper()
	select {
	case r := <-ch:
		return r
	case <-time.After(5 * time.Second):
		t.Fatal("Read stayed blocked")
		return readResult{}
	}
}

func readExactly(t *testing.T, s *Stream, n int) string {
	t.Helper()
	buf := make([]byte, n)
	if _, err := io.ReadFull(s, buf); err != nil {
		t.Fatalf("read %d bytes: %v", n, err)
	}
	return string(buf)
}

func TestStreamRunsArgvScriptFeedsStdinAndStreamsStdout(t *testing.T) {
	h := newHarness(t, writeFakeSSH(t, fakeSSHOK), nil)
	script := "cat; printf ' done'"
	s, err := h.p.Stream(context.Background(), gpuFence(), script, []byte("abc"))
	if err != nil {
		t.Fatal(err)
	}
	out, err := io.ReadAll(s)
	if err != nil || string(out) != "abc done" {
		t.Fatalf("out=%q err=%v", out, err)
	}
	if err := s.Close(); err != nil {
		t.Fatalf("clean exit should close without error: %v", err)
	}
	argv, _ := os.ReadFile(h.argvLog)
	lines := strings.Split(strings.TrimSuffix(string(argv), "\n"), "\n")
	if got, want := lines[len(lines)-1], streamCommand(script, []byte("abc")); got != want {
		t.Fatalf("remote command = %q, want %q", got, want)
	}
	if got := lines[len(lines)-2]; got != "user@gpu" {
		t.Fatalf("ssh target = %q", got)
	}
	if !strings.Contains(string(argv), "BatchMode=yes") || !strings.Contains(string(argv), "2222") {
		t.Fatalf("ssh args missing host options: %q", argv)
	}
}

func TestStreamCloseInterruptsABlockedReadAndKillsTheRemoteProcess(t *testing.T) {
	h := newHarness(t, writeFakeSSH(t, fakeSSHOK), nil)
	pidFile := filepath.Join(t.TempDir(), "pid")
	s, err := h.p.Stream(context.Background(), gpuFence(), "printf head; echo $$ > "+hosts.SHQuote(pidFile)+"; exec sleep 30", []byte{})
	if err != nil {
		t.Fatal(err)
	}
	if got := readExactly(t, s, 4); got != "head" {
		t.Fatalf("head=%q", got)
	}
	pid := readPid(t, pidFile)
	ch := blockedRead(s)
	time.Sleep(50 * time.Millisecond)
	started := time.Now()
	if err := s.Close(); err != nil {
		t.Fatalf("Close after kill should not report the kill as a failure: %v", err)
	}
	r := awaitRead(t, ch)
	if r.err == nil || errors.Is(r.err, io.EOF) {
		t.Fatalf("interrupted Read must fail, not look like a clean end: n=%d err=%v", r.n, r.err)
	}
	if time.Since(started) > 3*time.Second {
		t.Fatalf("Close took %v", time.Since(started))
	}
	waitDead(t, pid)
	if _, err := s.Read(make([]byte, 1)); !errors.Is(err, ErrStreamClosed) {
		t.Fatalf("Read after Close = %v, want ErrStreamClosed", err)
	}
	if err := s.Close(); err != nil {
		t.Fatalf("second Close = %v", err)
	}
}

func TestStreamContextCancelKillsTheRemoteProcessAndFailsTheRead(t *testing.T) {
	h := newHarness(t, writeFakeSSH(t, fakeSSHOK), nil)
	pidFile := filepath.Join(t.TempDir(), "pid")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	s, err := h.p.Stream(ctx, gpuFence(), "echo $$ > "+hosts.SHQuote(pidFile)+"; exec sleep 30", nil)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	pid := readPid(t, pidFile)
	ch := blockedRead(s)
	time.Sleep(50 * time.Millisecond)
	cancel()
	r := awaitRead(t, ch)
	if !errors.Is(r.err, context.Canceled) || portKind(r.err) != ports.PortUnavailable {
		t.Fatalf("canceled Read = %v (kind %v), want PortUnavailable wrapping context.Canceled", r.err, portKind(r.err))
	}
	waitDead(t, pid)
}

func TestStreamDeadlineIsReportedAsTimedOut(t *testing.T) {
	h := newHarness(t, writeFakeSSH(t, fakeSSHOK), nil)
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	s, err := h.p.Stream(ctx, gpuFence(), "exec sleep 30", nil)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	_, err = io.ReadAll(s)
	if !errors.Is(err, context.DeadlineExceeded) || !strings.Contains(err.Error(), "timed out") {
		t.Fatalf("deadline Read = %v", err)
	}
}

func TestStreamShortReadsDeliverEveryByteThenACleanEOF(t *testing.T) {
	h := newHarness(t, writeFakeSSH(t, fakeSSHOK), nil)
	s, err := h.p.Stream(context.Background(), gpuFence(), "printf abc; sleep 0.2; printf defgh", nil)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	buf := make([]byte, 1024)
	n, err := s.Read(buf)
	if err != nil || string(buf[:n]) != "abc" {
		t.Fatalf("first Read should return the bytes available so far: %q %v", buf[:n], err)
	}
	var rest bytes.Buffer
	small := make([]byte, 2)
	for {
		n, err := s.Read(small)
		rest.Write(small[:n])
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	if rest.String() != "defgh" {
		t.Fatalf("rest=%q", rest.String())
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestStreamPassesLargeOutputThroughWithoutBuffering(t *testing.T) {
	h := newHarness(t, writeFakeSSH(t, fakeSSHOK), nil)
	s, err := h.p.Stream(context.Background(), gpuFence(), "head -c 20000000 /dev/zero", nil)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	n, err := io.Copy(io.Discard, s)
	if err != nil || n != 20000000 {
		t.Fatalf("n=%d err=%v", n, err)
	}
}

func TestStreamExitCodeAndStderrComeBackFromClose(t *testing.T) {
	h := newHarness(t, writeFakeSSH(t, fakeSSHOK), nil)
	s, err := h.p.Stream(context.Background(), gpuFence(), "printf out; echo boom >&2; exit 3", nil)
	if err != nil {
		t.Fatal(err)
	}
	out, err := io.ReadAll(s)
	if err != nil || string(out) != "out" {
		t.Fatalf("a failing script still ends its stdout with a clean EOF: %q %v", out, err)
	}
	err = s.Close()
	if portKind(err) != ports.PortFailed || !strings.Contains(err.Error(), "boom") || !strings.Contains(err.Error(), "exit status: 3") {
		t.Fatalf("Close = %v (kind %v)", err, portKind(err))
	}
}

func TestStreamSSHTransportFailureIsUnavailable(t *testing.T) {
	h := newHarness(t, writeFakeSSH(t, fakeSSHRefused), nil)
	s, err := h.p.Stream(context.Background(), gpuFence(), "true", nil)
	if err != nil {
		t.Fatal(err)
	}
	if out, err := io.ReadAll(s); err != nil || len(out) != 0 {
		t.Fatalf("out=%q err=%v", out, err)
	}
	err = s.Close()
	if portKind(err) != ports.PortUnavailable || !strings.Contains(err.Error(), "Permission denied") {
		t.Fatalf("Close = %v (kind %v)", err, portKind(err))
	}
}

func TestStreamStaleOrRetiredFenceIsRefusedBeforeAnyProcessRuns(t *testing.T) {
	h := newHarness(t, writeFakeSSH(t, fakeSSHOK), nil)
	for _, fence := range []ports.HostFence{{HostID: "gpu", Generation: 6}, {HostID: "gone", Generation: 7}} {
		_, err := h.p.Stream(context.Background(), fence, "true", nil)
		if want := map[ports.HostID]ports.PortErrorKind{"gpu": ports.PortConflict, "gone": ports.PortNotFound}[fence.HostID]; portKind(err) != want {
			t.Fatalf("%v: err=%v kind=%v want %v", fence, err, portKind(err), want)
		}
	}
	if _, err := os.Stat(h.argvLog); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("ssh ran for a refused fence: %v", err)
	}
}

func TestStreamRefusesTheLocalHostAndACanceledContext(t *testing.T) {
	h := newHarness(t, writeFakeSSH(t, fakeSSHOK), nil)
	if _, err := h.p.Stream(context.Background(), localFence(), "true", nil); portKind(err) != ports.PortInvalidInput {
		t.Fatalf("local: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := h.p.Stream(ctx, gpuFence(), "true", nil); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled: %v", err)
	}
	if _, err := os.Stat(h.argvLog); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("ssh ran: %v", err)
	}
}

func TestStreamStdinWriteFailureIsAnErrorAndLeavesNothingRunning(t *testing.T) {
	h := newHarness(t, writeFakeSSH(t, fakeSSHRefused), nil)
	_, err := h.p.Stream(context.Background(), gpuFence(), "true", bytes.Repeat([]byte{7}, 8<<20))
	if portKind(err) != ports.PortFailed || !strings.Contains(err.Error(), "write stdin") {
		t.Fatalf("err=%v kind=%v", err, portKind(err))
	}
}

func TestStreamStalledStdinWriteIsBoundedByTheContext(t *testing.T) {
	h := newHarness(t, writeFakeSSH(t, fakeSSHOK), nil)
	pidFile := filepath.Join(t.TempDir(), "pid")
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	started := time.Now()
	_, err := h.p.Stream(ctx, gpuFence(), "echo $$ > "+hosts.SHQuote(pidFile)+"; exec sleep 30", bytes.Repeat([]byte{7}, 8<<20))
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("err=%v", err)
	}
	if time.Since(started) > 6*time.Second {
		t.Fatalf("stalled stdin took %v", time.Since(started))
	}
	waitDead(t, readPid(t, pidFile))
}

const fakeSSHD = `#!/bin/sh
printf '%s\n' "$@" > "$ARGV_LOG"
for a; do last=$a; done
exec 4<&0
setsid /bin/sh -c "$last" <&4 &
exec 4<&-
wait $!
`

const fakeSSHDHoldsChannel = `#!/bin/sh
for a; do last=$a; done
exec 4<&0
setsid /bin/sh -c "$last" <&4 4<&- | cat
`

const fakeSSHExec = `#!/bin/sh
for a; do last=$a; done
exec 4<&0 5>&1 >/dev/null
eval "exec $last" <&4 >&5 4<&- 5>&- &
exec 4<&- 5>&-
wait $!
`

func needSetsid(t *testing.T) {
	t.Helper()
	if _, err := exec.LookPath("setsid"); err != nil {
		t.Skip("setsid not available")
	}
}

func TestStreamCloseReclaimsAStderrHolderLeftBehindByTheLeader(t *testing.T) {
	h := newHarness(t, writeFakeSSH(t, fakeSSHOK), func(c *Config) { c.ReapTimeout = 300 * time.Millisecond })
	pidFile := filepath.Join(t.TempDir(), "pid")
	s, err := h.p.Stream(context.Background(), gpuFence(), "sh -c 'echo $$ > "+pidFile+"; exec sleep 30' >/dev/null & until [ -s "+pidFile+" ]; do sleep 0.01; done", nil)
	if err != nil {
		t.Fatal(err)
	}
	if out, err := io.ReadAll(s); err != nil || len(out) != 0 {
		t.Fatalf("out=%q err=%v", out, err)
	}
	pid := readPid(t, pidFile)
	started := time.Now()
	_ = s.Close()
	if time.Since(started) > 3*time.Second {
		t.Fatalf("Close took %v", time.Since(started))
	}
	select {
	case <-s.copied:
	default:
		t.Fatal("the stderr reader is still running after Close")
	}
	waitDead(t, pid)
}

func TestStreamCloseReclaimsTheStderrReaderEvenWhenAnotherGroupHoldsIt(t *testing.T) {
	needSetsid(t)
	h := newHarness(t, writeFakeSSH(t, fakeSSHOK), func(c *Config) { c.ReapTimeout = 300 * time.Millisecond })
	pidFile := filepath.Join(t.TempDir(), "pid")
	s, err := h.p.Stream(context.Background(), gpuFence(), "setsid sh -c 'echo $$ > "+pidFile+"; exec sleep 30' </dev/null >/dev/null &", []byte("x"))
	if err != nil {
		t.Fatal(err)
	}
	pid := readPid(t, pidFile)
	killOnCleanup(t, pid)
	_, _ = io.ReadAll(s)
	started := time.Now()
	_ = s.Close()
	if time.Since(started) > 3*time.Second {
		t.Fatalf("Close took %v", time.Since(started))
	}
	select {
	case <-s.copied:
	default:
		t.Fatal("the stderr reader is still running after Close")
	}
}

func TestStreamThatKeepsRunningAfterStdoutEndsIsAFailureNotASuccess(t *testing.T) {
	h := newHarness(t, writeFakeSSH(t, fakeSSHExec), func(c *Config) { c.ReapTimeout = 300 * time.Millisecond })
	s, err := h.p.Stream(context.Background(), gpuFence(), "printf x; exec >&-; sleep 30", nil)
	if err != nil {
		t.Fatal(err)
	}
	if out, err := io.ReadAll(s); err != nil || string(out) != "x" {
		t.Fatalf("out=%q err=%v", out, err)
	}
	err = s.Close()
	if portKind(err) != ports.PortFailed || !strings.Contains(err.Error(), "after stdout ended") {
		t.Fatalf("a forced kill after EOF must be reported: %v", err)
	}
}

func TestStreamCloseStopsTheRemoteCommandInItsOwnSession(t *testing.T) {
	needSetsid(t)
	h := newHarness(t, writeFakeSSH(t, fakeSSHD), nil)
	pidFile := filepath.Join(t.TempDir(), "pid")
	s, err := h.p.Stream(context.Background(), gpuFence(), "echo $$ > "+hosts.SHQuote(pidFile)+"; exec sleep 300", nil)
	if err != nil {
		t.Fatal(err)
	}
	pid := readPid(t, pidFile)
	guard := killOnCleanup(t, pid)
	remote, err1 := syscall.Getpgid(pid)
	local, err2 := syscall.Getpgid(s.cmd.Process.Pid)
	if err1 != nil || err2 != nil || remote == local {
		t.Fatalf("the fake remote must run outside the local ssh process group: remote=%d %v local=%d %v", remote, err1, local, err2)
	}
	ch := blockedRead(s)
	if err := s.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	awaitRead(t, ch)
	guard.waitDead(t)
}

func TestStreamRemoteWatchdogLetsANormalCommandFinishOnItsOwn(t *testing.T) {
	needSetsid(t)
	h := newHarness(t, writeFakeSSH(t, fakeSSHD), nil)
	s, err := h.p.Stream(context.Background(), gpuFence(), "printf ok; echo e >&2; exit 4", nil)
	if err != nil {
		t.Fatal(err)
	}
	out, err := io.ReadAll(s)
	if err != nil || string(out) != "ok" {
		t.Fatalf("out=%q err=%v", out, err)
	}
	started := time.Now()
	err = s.Close()
	if portKind(err) != ports.PortFailed || !strings.Contains(err.Error(), "exit status: 4") || !strings.Contains(err.Error(), "e") {
		t.Fatalf("exit code must come through the watchdog: %v", err)
	}
	if time.Since(started) > 2*time.Second {
		t.Fatalf("a finished command must not wait for stdin EOF: %v", time.Since(started))
	}
}

func TestStreamCancelStopsTheRemoteCommandWithOrWithoutStdinData(t *testing.T) {
	needSetsid(t)
	for _, stdin := range [][]byte{nil, []byte("payload")} {
		h := newHarness(t, writeFakeSSH(t, fakeSSHD), nil)
		pidFile := filepath.Join(t.TempDir(), "pid")
		ctx, cancel := context.WithCancel(context.Background())
		s, err := h.p.Stream(ctx, gpuFence(), "cat >/dev/null; echo $$ > "+hosts.SHQuote(pidFile)+"; exec sleep 300", stdin)
		if err != nil {
			t.Fatal(err)
		}
		pid := readPid(t, pidFile)
		guard := killOnCleanup(t, pid)
		cancel()
		_ = s.Close()
		guard.waitDead(t)
	}
}

func TestStreamStdinDataReachesTheRemoteScriptThenEnds(t *testing.T) {
	needSetsid(t)
	h := newHarness(t, writeFakeSSH(t, fakeSSHD), nil)
	s, err := h.p.Stream(context.Background(), gpuFence(), "wc -c | tr -d ' '", bytes.Repeat([]byte{7}, 300000))
	if err != nil {
		t.Fatal(err)
	}
	out, err := io.ReadAll(s)
	if err != nil || strings.TrimSpace(string(out)) != "300000" {
		t.Fatalf("out=%q err=%v", out, err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestStreamCloseStopsRemoteDescendantsThatOutliveTheScript(t *testing.T) {
	needSetsid(t)
	for name, script := range map[string]string{
		"holds stdout": "sh -c 'echo $$ > PID; exec sleep 300' &",
		"ignores TERM": "sh -c 'trap \"\" TERM; echo $$ > PID; while :; do sleep 1; done' &",
	} {
		h := newHarness(t, writeFakeSSH(t, fakeSSHDHoldsChannel), nil)
		pidFile := filepath.Join(t.TempDir(), "pid")
		s, err := h.p.Stream(context.Background(), gpuFence(), strings.ReplaceAll(script, "PID", pidFile), nil)
		if err != nil {
			t.Fatal(err)
		}
		pid := readPid(t, pidFile)
		guard := killOnCleanup(t, pid)
		time.Sleep(200 * time.Millisecond)
		if !alive(pid) {
			t.Fatalf("%s: descendant died before Close", name)
		}
		ch := blockedRead(s)
		_ = s.Close()
		awaitRead(t, ch)
		guard.waitDead(t)
	}
}

func TestStreamNeverSignalsAGroupItNoLongerOwns(t *testing.T) {
	h := newHarness(t, writeFakeSSH(t, fakeSSHOK), nil)
	var sent []int
	prev := signalGroup
	signalGroup = func(pgid int, sig syscall.Signal) {
		if syscall.Kill(pgid, 0) != nil {
			t.Errorf("signalled group %d after its leader was reaped", pgid)
		}
		sent = append(sent, pgid)
		prev(pgid, sig)
	}
	t.Cleanup(func() { signalGroup = prev })
	s, err := h.p.Stream(context.Background(), gpuFence(), "printf ok", nil)
	if err != nil {
		t.Fatal(err)
	}
	if out, err := io.ReadAll(s); err != nil || string(out) != "ok" {
		t.Fatalf("out=%q err=%v", out, err)
	}
	<-s.exited
	time.Sleep(100 * time.Millisecond)
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	if len(sent) == 0 || sent[0] != s.cmd.Process.Pid {
		t.Fatalf("Close must signal its own group: %v", sent)
	}
	n := len(sent)
	s.abort(errors.New("late"))
	if len(sent) != n {
		t.Fatalf("signalled after the leader was reaped: %v", sent)
	}
}

func waitFile(t *testing.T, path string) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if _, err := os.Stat(path); err == nil {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("%s never appeared", path)
}

func TestStreamCancelAfterTheWatchdogIsReadyStopsARemoteThatHasNotReadItsStdinData(t *testing.T) {
	needSetsid(t)
	h := newHarness(t, writeFakeSSH(t, fakeSSHD), nil)
	dir := t.TempDir()
	pidFile, marker := filepath.Join(dir, "pid"), filepath.Join(dir, "marker")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() {
		defer cancel()
		for end := time.Now().Add(5 * time.Second); time.Now().Before(end); time.Sleep(10 * time.Millisecond) {
			if _, err := os.Stat(pidFile); err == nil {
				return
			}
		}
	}()
	_, err := h.p.Stream(ctx, gpuFence(), "echo $$ > "+hosts.SHQuote(pidFile)+"; sleep 3; touch "+hosts.SHQuote(marker)+"; cat >/dev/null", bytes.Repeat([]byte{7}, 4<<20))
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err=%v", err)
	}
	pid := readPid(t, pidFile)
	guard := killOnCleanup(t, pid)
	guard.waitDead(t)
	time.Sleep(3500 * time.Millisecond)
	if _, err := os.Stat(marker); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the remote kept running after cancel: %v", err)
	}
}

const fakeSSHDSlowStart = `#!/bin/sh
for a; do last=$a; done
exec 4<&0
setsid /bin/sh -c ': > "$DETACHED"; sleep 1; : > "$STARTED"; eval "$0"' "$last" <&4 2>/dev/null &
exec 4<&-
wait $!
`

func TestStreamCancelBeforeTheWatchdogIsReadyNeverStartsTheRemoteScript(t *testing.T) {
	needSetsid(t)
	dir := t.TempDir()
	detached, started, pidFile := filepath.Join(dir, "detached"), filepath.Join(dir, "started"), filepath.Join(dir, "pid")
	t.Setenv("DETACHED", detached)
	t.Setenv("STARTED", started)
	h := newHarness(t, writeFakeSSH(t, fakeSSHDSlowStart), nil)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() {
		defer cancel()
		for end := time.Now().Add(5 * time.Second); time.Now().Before(end); time.Sleep(5 * time.Millisecond) {
			if _, err := os.Stat(detached); err == nil {
				return
			}
		}
	}()
	_, err := h.p.Stream(ctx, gpuFence(), "echo $$ > "+hosts.SHQuote(pidFile)+"; exec sleep 300", bytes.Repeat([]byte{7}, 4<<20))
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err=%v", err)
	}
	if _, err := os.Stat(started); err == nil {
		t.Fatal("the fake sshd started the remote before the cancel; the test did not cover the window")
	}
	waitFile(t, started)
	time.Sleep(1500 * time.Millisecond)
	if _, err := os.Stat(pidFile); err == nil {
		killOnCleanup(t, readPid(t, pidFile))
		t.Fatal("the remote script ran although its connection was already gone")
	}
}

const fakeSSHConfigDump = `#!/bin/sh
exec ssh -G -F "$SSH_CFG" "$@"
`

func TestStreamForcesADedicatedSSHConnectionOverAConfiguredControlMaster(t *testing.T) {
	if _, err := exec.LookPath("ssh"); err != nil {
		t.Skip("ssh not available")
	}
	cfg := filepath.Join(t.TempDir(), "ssh_config")
	if err := os.WriteFile(cfg, []byte("Host *\n ControlMaster auto\n ControlPath /tmp/agm-cm-%C\n ControlPersist yes\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("SSH_CFG", cfg)
	h := newHarness(t, writeFakeSSH(t, fakeSSHConfigDump), nil)
	s, err := h.p.Stream(context.Background(), gpuFence(), "true", nil)
	if err != nil {
		t.Fatal(err)
	}
	out, err := io.ReadAll(s)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatalf("ssh -G: %v", err)
	}
	var control []string
	for _, l := range strings.Split(string(out), "\n") {
		if strings.HasPrefix(l, "control") {
			control = append(control, l)
		}
	}
	if !slices.Contains(control, "controlmaster false") || slices.ContainsFunc(control, func(l string) bool { return strings.HasPrefix(l, "controlpath ") }) {
		t.Fatalf("stream must neither become nor use a ControlMaster: %q", control)
	}
}

func TestStreamDoesNotSignalOnceCloseHasStartedReaping(t *testing.T) {
	h := newHarness(t, writeFakeSSH(t, fakeSSHOK), nil)
	var after []int
	reaping := false
	prevSig, prevHook := signalGroup, beforeReap
	signalGroup = func(pgid int, sig syscall.Signal) {
		if reaping {
			after = append(after, pgid)
		}
		prevSig(pgid, sig)
	}
	beforeReap = func(s *Stream) {
		reaping = true
		s.abort(errors.New("late cancel callback"))
	}
	t.Cleanup(func() { signalGroup, beforeReap = prevSig, prevHook })
	s, err := h.p.Stream(context.Background(), gpuFence(), "exec sleep 30", nil)
	if err != nil {
		t.Fatal(err)
	}
	_ = s.Close()
	if len(after) != 0 {
		t.Fatalf("signalled group %v after Close sealed it for reaping", after)
	}
}

func TestStreamCloseGivesUpOnAStuckReapWithinItsDeadline(t *testing.T) {
	h := newHarness(t, writeFakeSSH(t, fakeSSHOK), func(c *Config) { c.ReapTimeout = 200 * time.Millisecond })
	release := make(chan struct{})
	prev := reapLeader
	reapLeader = func(cmd *exec.Cmd) error {
		<-release
		return cmd.Wait()
	}
	t.Cleanup(func() {
		close(release)
		reapLeader = prev
	})
	s, err := h.p.Stream(context.Background(), gpuFence(), "exec sleep 30", nil)
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- s.Close() }()
	select {
	case err = <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("Close waited past its deadline for a stuck reap")
	}
	if portKind(err) != ports.PortFailed || !strings.Contains(err.Error(), "did not exit") {
		t.Fatalf("a stuck reap must be reported: %v", err)
	}
}

func TestStreamCloseSharesOneDeadlineAcrossItsWaits(t *testing.T) {
	needSetsid(t)
	const reap = 300 * time.Millisecond
	h := newHarness(t, writeFakeSSH(t, fakeSSHOK), func(c *Config) { c.ReapTimeout = reap })
	release := make(chan struct{})
	prev := reapLeader
	reapLeader = func(cmd *exec.Cmd) error {
		<-release
		return cmd.Wait()
	}
	t.Cleanup(func() {
		close(release)
		reapLeader = prev
	})
	pidFile := filepath.Join(t.TempDir(), "pid")
	s, err := h.p.Stream(context.Background(), gpuFence(), "setsid sh -c 'echo $$ > "+pidFile+"; exec sleep 30' </dev/null >/dev/null &", nil)
	if err != nil {
		t.Fatal(err)
	}
	pid := readPid(t, pidFile)
	killOnCleanup(t, pid)
	if out, err := io.ReadAll(s); err != nil || len(out) != 0 {
		t.Fatalf("out=%q err=%v", out, err)
	}
	started := time.Now()
	err = s.Close()
	if took := time.Since(started); took > reap+150*time.Millisecond {
		t.Fatalf("Close took %v with stderr held elsewhere and a stuck reap, want about %v in total", took, reap)
	}
	if portKind(err) != ports.PortFailed || !strings.Contains(err.Error(), "did not exit") {
		t.Fatalf("a stuck reap must be reported: %v", err)
	}
}

func TestKillOnCleanupSkipsEveryRegistrationWhoseExitWasConfirmed(t *testing.T) {
	c := exec.Command("/bin/sh", "-c", "exit 0")
	if err := c.Run(); err != nil {
		t.Fatal(err)
	}
	pid := c.Process.Pid
	var sent []int
	prev := killPid
	killPid = func(p int) { sent = append(sent, p) }
	t.Cleanup(func() { killPid = prev })
	t.Run("same pid registered twice", func(t *testing.T) {
		first, second := killOnCleanup(t, pid), killOnCleanup(t, pid)
		first.waitDead(t)
		second.waitDead(t)
	})
	if len(sent) != 0 {
		t.Fatalf("signalled %v after both registrations confirmed the exit", sent)
	}
	t.Run("only one confirmed", func(t *testing.T) {
		killOnCleanup(t, pid).waitDead(t)
		killOnCleanup(t, pid)
	})
	if len(sent) != 1 || sent[0] != pid {
		t.Fatalf("the unconfirmed registration must still clean up exactly once: %v", sent)
	}
}
