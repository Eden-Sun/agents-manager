//go:build unix

package hostexec

import (
	"bufio"
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"slices"
	"strconv"
	"syscall"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/hosts"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

func TestGraceHelper(t *testing.T) {
	mode := os.Getenv("AM_GRACE_HELPER")
	if mode == "" {
		return
	}
	lifetime, err := os.OpenFile(os.Getenv("AM_GRACE_LIFETIME"), os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		t.Fatal(err)
	}
	if err := syscall.SetNonblock(int(lifetime.Fd()), false); err != nil {
		t.Fatal(err)
	}
	go func() {
		var data [1]byte
		if _, err := lifetime.Read(data[:]); err != io.EOF {
			os.Exit(2)
		}
		os.Exit(0)
	}()
	ready := os.Getenv("AM_GRACE_READY")
	lock := os.Getenv("AM_GRACE_LOCK")
	ch := make(chan os.Signal, 1)
	if mode == "child" || mode == "pipe-holder" {
		if mode == "child" {
			signal.Ignore(syscall.SIGTERM)
		} else {
			signal.Notify(ch, syscall.SIGTERM)
		}
		_, _ = os.Stdout.WriteString("child output\n")
		f, err := os.OpenFile(ready, os.O_WRONLY|syscall.O_NONBLOCK, 0)
		if err != nil {
			os.Exit(3)
		}
		_, _ = f.WriteString("ready\n")
		_ = f.Close()
		if mode == "pipe-holder" {
			<-ch
			if err := os.WriteFile(lock, []byte("child got SIGTERM"), 0o600); err != nil {
				os.Exit(8)
			}
		}
		select {}
	}
	signal.Notify(ch, syscall.SIGTERM)
	if mode == "parent" || mode == "exited" {
		childMode := "child"
		if mode == "exited" {
			childMode = "pipe-holder"
			if err := os.WriteFile(os.Getenv("AM_GRACE_LEADER"), []byte(strconv.Itoa(os.Getpid())+"\n"), 0o600); err != nil {
				os.Exit(9)
			}
		}
		child := exec.Command(os.Args[0], "-test.run=^TestGraceHelper$")
		child.Env = append(os.Environ(), "AM_GRACE_HELPER="+childMode)
		child.Stdout, child.Stderr = os.Stdout, os.Stderr
		if err := child.Start(); err != nil {
			os.Exit(4)
		}
		if mode == "exited" {
			os.Exit(0)
		}
	} else {
		if err := os.WriteFile(lock, []byte("held"), 0o600); err != nil {
			os.Exit(5)
		}
		f, err := os.OpenFile(ready, os.O_WRONLY|syscall.O_NONBLOCK, 0)
		if err != nil {
			os.Exit(6)
		}
		_, _ = f.WriteString("ready\n")
		_ = f.Close()
	}
	<-ch
	if mode == "lock" {
		if err := os.Remove(lock); err != nil {
			os.Exit(7)
		}
		_, _ = os.Stdout.WriteString("lock cleaned\n")
	}
	os.Exit(0)
}

func openGraceFIFO(t *testing.T, path string) *os.File {
	t.Helper()
	if err := syscall.Mkfifo(path, 0o600); err != nil {
		t.Fatal(err)
	}
	f, err := os.OpenFile(path, os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = f.Close() })
	return f
}

func TestGraceHelperExitsWhenFixtureCloses(t *testing.T) {
	dir := t.TempDir()
	ready := filepath.Join(dir, "ready")
	lifetime := filepath.Join(dir, "lifetime")
	openGraceFIFO(t, ready)
	owner := openGraceFIFO(t, lifetime)
	t.Setenv("AM_GRACE_HELPER", "child")
	t.Setenv("AM_GRACE_READY", ready)
	t.Setenv("AM_GRACE_LIFETIME", lifetime)
	t.Setenv("GORACE", "atexit_sleep_ms=0")

	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, exe, "-test.run=^TestGraceHelper$")
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	line, readErr := bufio.NewReader(out).ReadString('\n')
	closeErr := owner.Close()
	waitErr := cmd.Wait()
	if line != "child output\n" || readErr != nil || closeErr != nil || waitErr != nil {
		t.Fatalf("helper exit after fixture cleanup: stdout=%q, read=%v, close=%v, wait=%v", line, readErr, closeErr, waitErr)
	}
}

func runGraceHelper(t *testing.T, mode string, wantSignals ...syscall.Signal) (ports.ExecResult, error, string) {
	t.Helper()
	dir := t.TempDir()
	fifo := filepath.Join(dir, "ready")
	lifetime := filepath.Join(dir, "lifetime")
	leaderFile := filepath.Join(dir, "leader")
	lock := filepath.Join(dir, "index.lock")
	f := openGraceFIFO(t, fifo)
	openGraceFIFO(t, lifetime)
	t.Setenv("AM_GRACE_HELPER", mode)
	t.Setenv("GORACE", "atexit_sleep_ms=0")
	t.Setenv("AM_GRACE_READY", fifo)
	t.Setenv("AM_GRACE_LIFETIME", lifetime)
	t.Setenv("AM_GRACE_LEADER", leaderFile)
	t.Setenv("AM_GRACE_LOCK", lock)
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	h := newHarness(t, writeFakeSSH(t, fakeSSHOK), func(c *Config) { c.DrainTimeout = 5 * time.Second })
	grace := 2 * time.Second
	if mode == "exited" {
		grace = 10 * time.Second
	}
	base := ports.WithExecTermGrace(context.Background(), grace)
	ctx, cancel := context.WithCancel(base)
	defer cancel()
	wait := 3 * time.Second
	if mode == "exited" {
		ctx = ports.WithExecBudget(ctx, 5*time.Second)
		wait = 8 * time.Second
	}
	type outcome struct {
		res ports.ExecResult
		err error
	}
	done := make(chan outcome, 1)
	finished := make(chan struct{})
	prior := signalGroup
	var signals []syscall.Signal
	var signalErr error
	var group int
	signalGroup = func(pid int, sig syscall.Signal) {
		signals = append(signals, sig)
		group = pid
		if err := syscall.Kill(pid, 0); err != nil {
			signalErr = err
			return
		}
		prior(pid, sig)
	}
	t.Cleanup(func() {
		cancel()
		<-finished
		signalGroup = prior
	})
	go func() {
		defer close(finished)
		res, err := h.p.Exec(ctx, localFence(), "exec "+hosts.SHQuote(exe)+" -test.run=^TestGraceHelper$", nil)
		done <- outcome{res, err}
	}()
	ready := make(chan error, 1)
	go func() { var b [16]byte; _, err := f.Read(b[:]); ready <- err }()
	select {
	case err := <-ready:
		if err != nil {
			t.Fatal(err)
		}
	case out := <-done:
		t.Fatalf("process exited before ready: %+v %v", out.res, out.err)
	case <-time.After(10 * time.Second):
		t.Fatal("process did not become ready")
	}
	if mode == "exited" {
		pid := readPid(t, leaderFile)
		tick := time.NewTicker(10 * time.Millisecond)
		defer tick.Stop()
		deadline := time.After(4 * time.Second)
		for {
			exited, err := procExited(pid, false)
			if exited || errors.Is(err, syscall.ECHILD) {
				break
			}
			if err != nil {
				t.Fatal(err)
			}
			select {
			case <-tick.C:
			case <-deadline:
				t.Fatal("leader did not exit before timeout")
			}
		}
	} else {
		cancel()
	}
	select {
	case out := <-done:
		if signalErr != nil {
			t.Fatalf("attempted group signal after the leader was reaped: %v", signalErr)
		}
		if !slices.Equal(signals, wantSignals) {
			t.Fatalf("group signals = %v, want %v", signals, wantSignals)
		}
		if err := syscall.Kill(group, 0); !errors.Is(err, syscall.ESRCH) {
			t.Fatalf("leader was not reaped after group cleanup: %v", err)
		}
		return out.res, out.err, lock
	case <-time.After(wait):
		t.Fatal("process or output did not finish promptly")
		return ports.ExecResult{}, nil, lock
	}
}

func TestGraceKillsChildWhenLeaderExitsOnTerm(t *testing.T) {
	res, err, _ := runGraceHelper(t, "parent", syscall.SIGTERM, syscall.SIGKILL)
	if !errors.Is(err, context.Canceled) || res.Stdout != "child output\n" {
		t.Fatalf("result = %+v, error = %v", res, err)
	}
}

func TestGraceLetsLeaderRemoveLockBeforeExit(t *testing.T) {
	res, err, lock := runGraceHelper(t, "lock", syscall.SIGTERM, syscall.SIGKILL)
	if !errors.Is(err, context.Canceled) || res.Stdout != "lock cleaned\n" {
		t.Fatalf("result = %+v, error = %v", res, err)
	}
	if _, err := os.Stat(lock); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("lock still exists: %v", err)
	}
}

func TestTimeoutSkipsGraceForAnExitedLeaderWithOpenOutput(t *testing.T) {
	res, err, termMarker := runGraceHelper(t, "exited", syscall.SIGKILL)
	if !errors.Is(err, context.DeadlineExceeded) || portKind(err) != ports.PortUnavailable || res.Stdout != "child output\n" {
		t.Fatalf("result = %+v, error = %v, want timeout with the child's output", res, err)
	}
	if _, err := os.Stat(termMarker); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("pipe holder received SIGTERM: %v", err)
	}
}
