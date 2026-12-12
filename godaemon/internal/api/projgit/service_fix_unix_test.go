//go:build unix

package projgit

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/hosts"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

func bumpGeneration(t *testing.T, w *gitWorld) {
	t.Helper()
	auth, ok := w.svc.git.Auth.(liveAuth)
	if !ok {
		t.Fatalf("auth = %T", w.svc.git.Auth)
	}
	auth.SetLive(hosts.LocalHost, 7)
}

func TestCommitAndPushTakeTheHostFenceOnce(t *testing.T) {
	for name, run := range map[string]func(context.Context, *Service) (map[string]any, error){
		"commit": func(ctx context.Context, s *Service) (map[string]any, error) { return s.Commit(ctx, "p1", "fenced") },
		"push":   func(ctx context.Context, s *Service) (map[string]any, error) { return s.Push(ctx, "p1") },
	} {
		t.Run(name, func(t *testing.T) {
			w := newGitRepo(t)
			w.publish(t)
			put(t, filepath.Join(w.dir, "a.txt"), "two\n", 0o600)
			if name == "push" {
				rawGit(t, w.dir, "commit", "-qam", "second")
			}
			bumped := false
			w.exec.after = func(args string) {
				if !bumped && strings.HasPrefix(args, "'status'") {
					bumped = true
					bumpGeneration(t, w)
				}
			}
			if _, err := run(context.Background(), w.svc); err != nil {
				t.Fatal(err)
			}
			gens := w.exec.fenceGens()
			if len(gens) < 2 {
				t.Fatalf("steps = %v", gens)
			}
			for _, g := range gens {
				if g != gens[0] {
					t.Fatalf("fences across one operation = %v, want the first fence reused", gens)
				}
			}
		})
	}
}

func TestALocalGitTimeoutTermsTheGroupBeforeKillingIt(t *testing.T) {
	w := newGitRepo(t)
	put(t, filepath.Join(w.dir, "a.txt"), "two\n", 0o600)
	marker := filepath.Join(w.base, "termed")
	g, block := newGate(t, w)
	hook := "#!/bin/sh\ntrap 'echo termed > " + marker + "; exit 143' TERM\n" + block
	put(t, filepath.Join(w.dir, ".git", "hooks", "pre-commit"), hook, 0o700)
	w.exec.before = func(args string) (ports.ExecResult, error, bool) {
		if strings.Contains(args, "'commit'") {
			w.exec.budget = 2 * time.Second
		}
		return ports.ExecResult{}, nil, false
	}
	done := make(chan error, 1)
	go func() {
		_, err := w.svc.Commit(context.Background(), "p1", "slow hook")
		done <- err
	}()
	g.wait(t, done)
	err := result(t, done)
	wantUpstream(t, err, "git command timed out")
	if _, statErr := os.Stat(marker); statErr != nil {
		t.Fatalf("the hook never saw SIGTERM (only SIGKILL leaves no trap run): %v", statErr)
	}
	wantNoLock(t, w)
}
