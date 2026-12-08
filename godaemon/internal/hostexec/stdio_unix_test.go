//go:build unix

package hostexec

import (
	"context"
	"errors"
	"io"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

func spawnSh(t *testing.T, script string, env map[string]string) ports.StdioProcess {
	t.Helper()
	p, err := Stdio{}.Spawn(context.Background(), ports.StdioSpec{Program: "/bin/sh", Args: []string{"-c", script}, Env: env})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = p.Close() })
	return p
}

func deadline(t *testing.T, d time.Duration) context.Context {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), d)
	t.Cleanup(cancel)
	return ctx
}

func TestStdioKeepsOneProcessAcrossRoundsAndSeesItsEnv(t *testing.T) {
	p := spawnSh(t, `while IFS= read -r l; do echo "$CODEX_HOME:$$:$l"; done; printf tail`, map[string]string{"CODEX_HOME": "/h"})
	ctx := deadline(t, 10*time.Second)
	var first string
	for _, msg := range []string{"one", strings.Repeat("x", 200_000)} {
		if err := p.WriteLine(ctx, []byte(msg)); err != nil {
			t.Fatal(err)
		}
		got, err := p.ReadLine(ctx)
		if err != nil || !strings.HasPrefix(string(got), "/h:") || !strings.HasSuffix(string(got), ":"+msg) {
			t.Fatalf("reply = %.80q, %v", got, err)
		}
		pid := strings.Split(string(got), ":")[1]
		if first != "" && pid != first {
			t.Fatalf("pid changed %s -> %s", first, pid)
		}
		first = pid
	}
}

func TestStdioReadTimeoutLosesNothingAndExitIsEOF(t *testing.T) {
	p := spawnSh(t, `read -r l; echo late; printf partial`, nil)
	if _, err := p.ReadLine(deadline(t, 50*time.Millisecond)); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("err = %v", err)
	}
	ctx := deadline(t, 10*time.Second)
	if err := p.WriteLine(ctx, []byte("go")); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"late", "partial"} {
		if got, err := p.ReadLine(ctx); err != nil || string(got) != want {
			t.Fatalf("got %q, %v", got, err)
		}
	}
	if _, err := p.ReadLine(ctx); !errors.Is(err, io.EOF) {
		t.Fatalf("after exit err = %v", err)
	}
}

func TestStdioCloseKillsTheWholeGroupAndABlockedWriteHonorsTheDeadline(t *testing.T) {
	p := spawnSh(t, `sleep 60 & echo $!; wait`, nil)
	ctx := deadline(t, 10*time.Second)
	line, err := p.ReadLine(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := p.WriteLine(deadline(t, 100*time.Millisecond), make([]byte, 4<<20)); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("write err = %v", err)
	}
	if err := p.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := p.ReadLine(ctx); !errors.Is(err, io.EOF) {
		t.Fatalf("read after close = %v", err)
	}
	var pid int
	for _, c := range string(line) {
		pid = pid*10 + int(c-'0')
	}
	for range 200 {
		if errors.Is(syscall.Kill(pid, 0), syscall.ESRCH) {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("grandchild %d survived Close", pid)
}

func TestStdioSpawnFailureIsUnavailable(t *testing.T) {
	_, err := Stdio{}.Spawn(context.Background(), ports.StdioSpec{Program: "/nonexistent/codex"})
	var pe *ports.PortError
	if !errors.As(err, &pe) || pe.Kind != ports.PortUnavailable {
		t.Fatalf("err = %v", err)
	}
}
