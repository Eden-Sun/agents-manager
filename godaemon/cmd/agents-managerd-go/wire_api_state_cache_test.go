package main

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/herdrshim"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

type countingLocalFS struct {
	ports.LocalFS
	reads int
}

func (f *countingLocalFS) ReadFile(ctx context.Context, path string, maxBytes int64) ([]byte, error) {
	f.reads++
	return f.LocalFS.ReadFile(ctx, path, maxBytes)
}

func TestLocalShimVerdictIsReadOncePerFileVersion(t *testing.T) {
	c := shadowCore(t, nil)
	s := apiStateSources{c}
	dir, err := c.rt.RuntimeMeta.BotDir("shim-cache-bot")
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "bin", "herdr")
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	fs := &countingLocalFS{LocalFS: c.rt.LocalFS}
	c.rt.LocalFS = fs
	write := func(body string, at time.Time) {
		t.Helper()
		if err := os.WriteFile(path, []byte(body), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(path, at, at); err != nil {
			t.Fatal(err)
		}
	}
	expect := func(step string, hasRun, stale bool, reads int) {
		t.Helper()
		for i := 0; i < 3; i++ {
			if got := s.LocalShimStale("shim-cache-bot", hasRun); got != stale {
				t.Fatalf("%s: stale=%v, want %v", step, got, stale)
			}
		}
		if fs.reads != reads {
			t.Fatalf("%s: shim read %d times, want %d", step, fs.reads, reads)
		}
	}
	current := herdrshim.HerdrShim()
	base := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)

	expect("no file, no run", false, false, 0)
	expect("no file, running", true, true, 3)
	fs.reads = 0
	write(current, base)
	expect("current shim", true, false, 1)
	expect("current shim, no run", false, false, 1)
	write(current[:len(current)-1]+"#", base.Add(time.Second))
	expect("same size, newer", true, true, 2)
	write(current, base.Add(2*time.Second))
	expect("restored", true, false, 3)
	write("old shim", base.Add(2*time.Second))
	expect("different size, same time", true, true, 4)
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	expect("removed, no run", false, false, 4)
	write(current, base.Add(2*time.Second))
	expect("recreated with an earlier verdict's size and time", true, false, 5)
}

type countingFlags struct{ calls int }

func (f *countingFlags) SendNowFlags(context.Context) (bool, bool) {
	f.calls++
	return true, false
}

func TestRequestSendNowFlagsReadTheSettingsOnce(t *testing.T) {
	src := &countingFlags{}
	flags := &requestSendNowFlags{src: src}
	for i := 0; i < 5; i++ {
		if codex, agy := flags.SendNowFlags(context.Background()); !codex || agy {
			t.Fatalf("flags = %v %v", codex, agy)
		}
	}
	if src.calls != 1 {
		t.Fatalf("settings read %d times in one request", src.calls)
	}
}

func TestARequestScopedStateSourceDecidesWiringOnce(t *testing.T) {
	ctx := context.Background()
	s := apiStateSources{shadowCore(t, nil)}
	wired := s.ForRequest(ctx)
	github := s.c.api.state.GitHub
	t.Cleanup(func() { s.c.api.state.GitHub = github })
	s.c.api.state.GitHub = nil
	unwired := s.ForRequest(ctx)
	s.c.api.state.GitHub = github

	if _, err := wired.Config(ctx); err != nil {
		t.Fatalf("wired Config: %v", err)
	}
	if _, err := wired.RunValue(ctx, dbBot(), nil, nil); err != nil {
		t.Fatalf("wired RunValue: %v", err)
	}
	if _, err := wired.Top(ctx); err != nil {
		t.Fatalf("wired Top: %v", err)
	}
	_, cfgErr := unwired.Config(ctx)
	_, runErr := unwired.RunValue(ctx, dbBot(), nil, nil)
	_, topErr := unwired.Top(ctx)
	for name, err := range map[string]error{"Config": cfgErr, "RunValue": runErr, "Top": topErr} {
		wantPortUnavailable(t, "request "+name, err, "github")
	}
}
