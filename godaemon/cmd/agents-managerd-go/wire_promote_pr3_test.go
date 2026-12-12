//go:build unix

package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/api/cclass"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/runners/promote"
)

type pr3BlockingPromoter struct {
	started chan struct{}
	release chan struct{}
	ctxErr  error
}

func (f *pr3BlockingPromoter) Promote(ctx context.Context, botID string, req cclass.PromoteRequest) (map[string]any, error) {
	close(f.started)
	<-f.release
	f.ctxErr = ctx.Err()
	return map[string]any{"bot_id": "pr3-new-" + botID}, nil
}

type pr3PanickingPromoter struct{}

func (pr3PanickingPromoter) Promote(context.Context, string, cclass.PromoteRequest) (map[string]any, error) {
	panic("pr3 tracked boom")
}

func TestPR3TrackedPromoterWaitsThroughCallerCancel(t *testing.T) {
	c := shadowCore(t, nil)
	fake := &pr3BlockingPromoter{started: make(chan struct{}), release: make(chan struct{})}
	tp := trackedPromoter{c: c, next: fake}

	ctx, cancel := context.WithCancel(context.Background())
	type outcome struct {
		out map[string]any
		err error
	}
	done := make(chan outcome, 1)
	go func() {
		out, err := tp.Promote(ctx, "pr3child", cclass.PromoteRequest{})
		done <- outcome{out, err}
	}()
	<-fake.started
	cancel()
	select {
	case <-done:
		t.Fatal("tracked promote returned early on caller cancel")
	case <-time.After(300 * time.Millisecond):
	}
	close(fake.release)
	select {
	case r := <-done:
		if r.err != nil {
			t.Fatalf("promote after cancel: %v", r.err)
		}
		if r.out["bot_id"] != "pr3-new-pr3child" {
			t.Fatalf("out = %v", r.out)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("tracked promote did not finish after release")
	}
	if fake.ctxErr != nil {
		t.Fatalf("detached work must not see caller cancellation, got %v", fake.ctxErr)
	}
}

func TestPR3TrackedPromoterPanicBecomesUpstream(t *testing.T) {
	c := shadowCore(t, nil)
	tp := trackedPromoter{c: c, next: pr3PanickingPromoter{}}
	_, err := tp.Promote(context.Background(), "pr3child", cclass.PromoteRequest{})
	if err == nil {
		t.Fatal("panic must surface as an error")
	}
	var lc *ports.LcError
	if !errors.As(err, &lc) || lc.Kind != ports.LcUpstream {
		t.Fatalf("error = %T %v, want LcUpstream", err, err)
	}
	if !strings.Contains(err.Error(), "panicked") || !strings.Contains(err.Error(), "pr3 tracked boom") {
		t.Fatalf("error = %q", err)
	}
}

type pr3PanicSeedDeps struct {
	promote.Deps
}

func (pr3PanicSeedDeps) SeedSessionRun(context.Context, string, string, string, string) error {
	panic("pr3 seed boom")
}

func TestPR3CancelAfterChildStoppedStillFinishesPromote(t *testing.T) {
	var repo, cfgDir, dataDir string
	c := shadowCore(t, pr1Options(t, &repo, &cfgDir, &dataDir))
	if raw, err := os.ReadFile(filepath.Join(dataDir, "config.toml")); err == nil {
		if err := os.WriteFile(filepath.Join(c.shadowRoot, "config.toml"), raw, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	src, _ := pr1Seed(t, c, repo, cfgDir)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	live := &pr1LiveDeps{Deps: c.hostSvc.promoter.D, c: c, src: src, onStop: cancel}
	c.hostSvc.promoter.D = live

	resp, err := c.hosts.cclass.Promoter.Promote(ctx, "pr1child", cclass.PromoteRequest{})
	if err != nil {
		t.Fatalf("promote must finish despite caller cancel after stop: %v", err)
	}
	newID, _ := resp["bot_id"].(string)
	if newID == "" || newID == "pr1child" {
		t.Fatalf("new bot id = %q", newID)
	}
	if live.stopCalls != 1 {
		t.Fatalf("StopBotLocked calls = %d, want 1", live.stopCalls)
	}
	if n := pr1QueryInt(t, c, "SELECT COUNT(*) FROM bots WHERE id=? AND managed_by='user' AND parent_bot_id IS NULL", newID); n != 1 {
		t.Fatalf("new bot must exist as top-level, got %d", n)
	}
	if n := pr1QueryInt(t, c, "SELECT COUNT(*) FROM bots WHERE id='pr1child' AND deleted_at IS NULL"); n != 0 {
		t.Fatalf("child must be retired, live rows = %d", n)
	}
	if n := pr1QueryInt(t, c, "SELECT COUNT(*) FROM intents WHERE kind='promote' AND subject_id='pr1child' AND status IN ('pending','running')"); n != 0 {
		t.Fatalf("intent must be completed, open = %d", n)
	}
}

func TestPR3PanicAfterIntentLeavesIntentOpen(t *testing.T) {
	var repo, cfgDir, dataDir string
	c := shadowCore(t, pr1Options(t, &repo, &cfgDir, &dataDir))
	if raw, err := os.ReadFile(filepath.Join(dataDir, "config.toml")); err == nil {
		if err := os.WriteFile(filepath.Join(c.shadowRoot, "config.toml"), raw, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	src, _ := pr1Seed(t, c, repo, cfgDir)
	live := &pr1LiveDeps{Deps: c.hostSvc.promoter.D, c: c, src: src}
	c.hostSvc.promoter.D = pr3PanicSeedDeps{Deps: live}

	_, err := c.hosts.cclass.Promoter.Promote(context.Background(), "pr1child", cclass.PromoteRequest{})
	if err == nil {
		t.Fatal("panic after intent must surface as an error")
	}
	var lc *ports.LcError
	if !errors.As(err, &lc) || lc.Kind != ports.LcUpstream {
		t.Fatalf("error = %T %v, want LcUpstream", err, err)
	}
	if n := pr1QueryInt(t, c, "SELECT COUNT(*) FROM intents WHERE kind='promote' AND subject_id='pr1child' AND status IN ('pending','running')"); n != 1 {
		t.Fatalf("intent must remain open for recovery after panic, open = %d", n)
	}
	if n := pr1QueryInt(t, c, "SELECT COUNT(*) FROM bots WHERE id='pr1child' AND deleted_at IS NULL"); n != 1 {
		t.Fatalf("child must not be retired after panic, live rows = %d", n)
	}
}
