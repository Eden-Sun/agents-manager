package main

import (
	"context"
	"os"
	"os/exec"
	"runtime"
	"strconv"
	"sync"
	"testing"
	"time"
	"unsafe"

	"golang.org/x/sys/unix"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
)

func TestLiveCoreStartup(t *testing.T) {
	if os.Getenv("GO_TEST_LIVE_CORE_CHILD") != "1" {
		exe, err := os.Executable()
		if err != nil {
			t.Fatal(err)
		}
		dir := t.TempDir()
		child := exec.Command(exe, "-test.run=^TestLiveCoreStartup$", "-test.timeout=90s", "-test.v")
		child.Dir = dir
		child.Env = []string{"GO_TEST_LIVE_CORE_CHILD=1", "HOME=" + dir, "TMPDIR=" + dir, "PATH=" + dir, "XDG_RUNTIME_DIR=" + dir}
		out, err := child.CombinedOutput()
		if err != nil {
			t.Fatalf("%v\n%s", err, out)
		}
		t.Log(string(out))
		return
	}
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	if err := unix.Prctl(unix.PR_SET_NO_NEW_PRIVS, 1, 0, 0, 0); err != nil {
		t.Fatal(err)
	}
	filter := []unix.SockFilter{{Code: unix.BPF_LD | unix.BPF_W | unix.BPF_ABS}}
	for _, nr := range []uint32{unix.SYS_CONNECT, unix.SYS_EXECVE, unix.SYS_EXECVEAT} {
		filter = append(filter, unix.SockFilter{Code: unix.BPF_JMP | unix.BPF_JEQ | unix.BPF_K, K: nr, Jf: 1}, unix.SockFilter{Code: unix.BPF_RET | unix.BPF_K, K: unix.SECCOMP_RET_ERRNO | uint32(unix.EPERM)})
	}
	filter = append(filter, unix.SockFilter{Code: unix.BPF_RET | unix.BPF_K, K: unix.SECCOMP_RET_ALLOW})
	prog := unix.SockFprog{Len: uint16(len(filter)), Filter: &filter[0]}
	if rc, _, errno := unix.Syscall(unix.SYS_SECCOMP, unix.SECCOMP_SET_MODE_FILTER, unix.SECCOMP_FILTER_FLAG_TSYNC, uintptr(unsafe.Pointer(&prog))); rc != 0 {
		t.Fatalf("isolation failed: %d %v", rc, errno)
	}
	opts := liveFixture(t)
	if err := os.WriteFile(config.PathIn(opts.dataDir), []byte("[server]\nlisten='127.0.0.1:45678'\nexternal_access=false\n"), 0600); err != nil {
		t.Fatal(err)
	}
	checkFiles := preserveLiveFiles(t, opts.dataDir)
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()
	built := make(chan *core, 1)
	var started sync.Map
	completed := map[string]bool{}
	afterBuild = func(c *core) {
		for i, s := range c.recover {
			c.recover[i].run = func(ctx context.Context) error {
				if err := s.run(ctx); err != nil {
					return err
				}
				completed[s.name] = true
				return nil
			}
		}
		for i, l := range c.loops {
			c.loops[i].run = func(ctx context.Context) { started.Store(l.name, true); l.run(ctx) }
		}
		built <- c
	}
	port := freePort(t)
	done := make(chan error, 1)
	go func() {
		done <- serve(ctx, []string{"--live", "--data-dir", opts.dataDir, "--port", strconv.Itoa(port)})
	}()
	var c *core
	select {
	case c = <-built:
	case err := <-done:
		t.Fatalf("assembly: %v", err)
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	ready := make(chan error, 1)
	go func() { ready <- c.state.Startup.WaitReady(ctx) }()
	select {
	case err := <-ready:
		if err != nil {
			t.Fatal(err)
		}
	case err := <-done:
		t.Fatalf("startup: %v", err)
	}
	if !c.loopsStarted || len(completed) != len(c.recover) || !completed["project-config"] || !completed["herdr maintenance arm_on_startup"] {
		t.Errorf("incomplete startup: %d/%d steps", len(completed), len(c.recover))
	}
	pending := func() []string {
		var out []string
		for name := range knownLoops {
			if name == "herdr-maintenance" || name == "codex-live" {
				continue
			}
			if _, ok := started.Load(name); !ok {
				out = append(out, name)
			}
		}
		return out
	}
	for deadline := time.Now().Add(10 * time.Second); len(pending()) > 0 && time.Now().Before(deadline); {
		time.Sleep(10 * time.Millisecond)
	}
	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	for _, name := range pending() {
		t.Errorf("loop never started: %s", name)
	}
	checkFiles(true)
	if left := c.state.Background.Unfinished(); len(left) != 0 {
		t.Fatal(left)
	}
	if c.conn.Ping() == nil {
		t.Fatal("pool still open")
	}
	t.Logf("recovery=%d loops=%d", len(c.recover), len(c.loops))
}
