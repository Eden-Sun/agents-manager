//go:build unix

package hostexec

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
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
	ready := os.Getenv("AM_GRACE_READY")
	lock := os.Getenv("AM_GRACE_LOCK")
	ch := make(chan os.Signal, 1)
	if mode == "child" || mode == "pipe-holder" {
		if mode == "child" {
			signal.Ignore(syscall.SIGTERM)
		} else {
			signal.Notify(ch, syscall.SIGTERM)
		}
		if err := os.WriteFile(os.Getenv("AM_GRACE_PID"), []byte(strconv.Itoa(os.Getpid())), 0o600); err != nil {
			os.Exit(2)
		}
		_, _ = os.Stdout.WriteString("child output\n")
		f, err := os.OpenFile(ready, os.O_WRONLY, 0)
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
		f, err := os.OpenFile(ready, os.O_WRONLY, 0)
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

func runGraceHelper(t *testing.T, mode string) (ports.ExecResult, error, string) {
	t.Helper()
	dir := t.TempDir()
	fifo := filepath.Join(dir, "ready")
	pidFile := filepath.Join(dir, "pid")
	leaderFile := filepath.Join(dir, "leader")
	lock := filepath.Join(dir, "index.lock")
	if err := syscall.Mkfifo(fifo, 0o600); err != nil {
		t.Fatal(err)
	}
	f, err := os.OpenFile(fifo, os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	t.Setenv("AM_GRACE_HELPER", mode)
	t.Setenv("GORACE", "atexit_sleep_ms=0")
	t.Setenv("AM_GRACE_READY", fifo)
	t.Setenv("AM_GRACE_PID", pidFile)
	t.Setenv("AM_GRACE_LEADER", leaderFile)
	t.Setenv("AM_GRACE_LOCK", lock)
	t.Cleanup(func() {
		data, err := os.ReadFile(pidFile)
		if err == nil {
			if pid, err := strconv.Atoi(strings.TrimSpace(string(data))); err == nil && pid > 1 {
				_ = syscall.Kill(pid, syscall.SIGKILL)
			}
		}
	})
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
	go func() {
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
		waitDead(t, readPid(t, leaderFile))
	} else {
		cancel()
	}
	select {
	case out := <-done:
		return out.res, out.err, lock
	case <-time.After(wait):
		t.Fatal("process or output did not finish promptly")
		return ports.ExecResult{}, nil, lock
	}
}

func TestGraceKillsChildWhenLeaderExitsOnTerm(t *testing.T) {
	res, err, _ := runGraceHelper(t, "parent")
	if !errors.Is(err, context.Canceled) || res.Stdout != "child output\n" {
		t.Fatalf("result = %+v, error = %v", res, err)
	}
}

func TestGraceLetsLeaderRemoveLockBeforeExit(t *testing.T) {
	res, err, lock := runGraceHelper(t, "lock")
	if !errors.Is(err, context.Canceled) || res.Stdout != "lock cleaned\n" {
		t.Fatalf("result = %+v, error = %v", res, err)
	}
	if _, err := os.Stat(lock); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("lock still exists: %v", err)
	}
}

func TestTimeoutSkipsGraceForAReapedLeaderWithOpenOutput(t *testing.T) {
	res, err, termMarker := runGraceHelper(t, "exited")
	if !errors.Is(err, context.DeadlineExceeded) || portKind(err) != ports.PortUnavailable || res.Stdout != "child output\n" {
		t.Fatalf("result = %+v, error = %v, want timeout with the child's output", res, err)
	}
	if _, err := os.Stat(termMarker); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("pipe holder received SIGTERM: %v", err)
	}
}
