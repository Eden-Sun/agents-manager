//go:build unix

package gitsh

import (
	"context"
	"errors"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/hostexec"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/hosts"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

type localExecWithGit struct {
	*hostexec.Port
	bin string
}

func (e localExecWithGit) Exec(ctx context.Context, fence ports.HostFence, script string, stdin []byte) (ports.ExecResult, error) {
	script = pathFix + "export PATH=" + hosts.SHQuote(e.bin) + ":\"$PATH\"\n" + strings.TrimPrefix(script, pathFix)
	return e.Port.Exec(ctx, fence, script, stdin)
}

func TestGitTimeoutHelper(t *testing.T) {
	lock := os.Getenv("AM_GIT_TIMEOUT_LOCK")
	if lock == "" {
		return
	}
	term := make(chan os.Signal, 1)
	signal.Notify(term, syscall.SIGTERM)
	if err := os.WriteFile(lock, []byte("held"), 0o600); err != nil {
		t.Fatal(err)
	}
	<-term
	<-time.After(time.Second)
	if err := os.Remove(lock); err != nil {
		t.Fatal(err)
	}
}

func TestLocalGitTimeoutLetsGitRemoveItsLock(t *testing.T) {
	dir := t.TempDir()
	lock := filepath.Join(dir, "index.lock")
	t.Setenv("AM_GIT_TIMEOUT_LOCK", lock)
	t.Setenv("GORACE", "atexit_sleep_ms=0")
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	fakeGit := "#!/bin/sh\nexec " + hosts.SHQuote(exe) + " -test.run=^TestGitTimeoutHelper$\n"
	if err := os.WriteFile(filepath.Join(dir, "git"), []byte(fakeGit), 0o700); err != nil {
		t.Fatal(err)
	}
	s := Session{
		r:     Runner{Exec: localExecWithGit{hostexec.New(hostexec.Config{}), dir}},
		fence: ports.HostFence{HostID: hosts.LocalHost},
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	t.Cleanup(func() {
		cancel()
		for range done {
		}
	})
	go func() {
		defer close(done)
		_, err := s.Git(ctx, dir, []string{"add", "-A"}, 4*time.Second)
		done <- err
	}()

	ticker := time.NewTicker(10 * time.Millisecond)
	defer ticker.Stop()
	readyBy := time.After(3 * time.Second)
	locked := false
	for !locked {
		select {
		case err := <-done:
			t.Fatalf("git exited before taking the lock: %v", err)
		case <-readyBy:
			t.Fatal("git never took the lock")
		case <-ticker.C:
			if _, err := os.Stat(lock); err == nil {
				locked = true
			} else if !errors.Is(err, os.ErrNotExist) {
				t.Fatal(err)
			}
		}
	}
	select {
	case err := <-done:
		if err == nil || err.Error() != "git command timed out after 4s" {
			t.Fatalf("git error = %v, want timeout", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("git did not return after timeout")
	}
	if _, err := os.Stat(lock); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("git did not clean the lock: %v", err)
	}
}
