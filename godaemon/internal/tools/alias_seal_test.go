package tools

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/hostauth"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

func TestDetectionAndAliasPollShareTheRejectionSnapshot(t *testing.T) {
	ctx := context.Background()
	cache := NewCache()
	auth := hostauth.New("/home/fixture", hostauth.Hooks{})
	next := func() ports.HostFence {
		t.Helper()
		f, err := auth.Fence(ctx, LocalHost)
		if err != nil || f == nil {
			t.Fatalf("fence: %v", err)
		}
		return *f
	}
	out := "AM_ALIAS cc3='CLAUDE_CONFIG_DIR=$HOME/.x;TOKEN=FAKE_SECRET claude'\nAM_ALIAS_END\n"
	exec := newScriptedExec(func(string) string { return out })
	deps := localDeps(exec, auth, nil)
	deps.Cache = cache
	detected, err := Detect(ctx, deps, LocalHost, next())
	if err != nil || strings.Contains(detected.ProbeOut, "FAKE_SECRET") {
		t.Fatalf("unsafe detection: %v", err)
	}
	check := func(blocked bool) {
		t.Helper()
		snapshot, ok := cache.Snapshot(LocalHost)
		raw, err := json.Marshal(snapshot)
		if !ok || err != nil || strings.Contains(string(raw), "FAKE_SECRET") ||
			strings.Contains(string(raw), "unsyncable") || slices.Contains(snapshot.UnsyncableAliases, "cc3") != blocked {
			t.Fatal("unsafe or incomplete alias snapshot")
		}
	}
	check(true)
	old := next()
	out = "AM_ALIAS cc3='claude'\n"
	if _, ok := cache.PollAliases(ctx, auth, exec, next()); ok {
		t.Fatal("an incomplete poll was accepted")
	}
	if _, err := Detect(ctx, deps, LocalHost, next()); err != nil {
		t.Fatal(err)
	}
	check(true)
	out += "AM_ALIAS_END\n"
	if _, ok := cache.PollAliases(ctx, auth, exec, old); ok {
		t.Fatal("an older poll overwrote a newer detection")
	}
	check(true)
	if _, ok := cache.PollAliases(ctx, auth, exec, next()); !ok {
		t.Fatal("a complete poll was rejected")
	}
	check(false)
}

func TestAliasPollFiltersLoginShellOutputBeforeItLeavesTheHost(t *testing.T) {
	home := t.TempDir()
	shell := filepath.Join(home, "login")
	writeExec(t, shell, "#!/bin/sh\nprintf \"alias cc3='TOKEN=FAKE_SECRET claude'\\n"+"alias cc4='CLAUDE_CODE_MAX_OUTPUT_TOKENS=4096 claude'\\n\"\n")
	exec := newShellExec(t, shell, os.Getenv("PATH"), home)
	result, err := exec.Exec(context.Background(), fence(LocalHost), AliasSh, nil)
	if err != nil || result.ExitCode != 0 || !aliasProbeComplete(result.Stdout) ||
		!strings.Contains(result.Stdout, "AM_ALIAS_BLOCKED cc3") ||
		!strings.Contains(result.Stdout, "alias cc4='CLAUDE_CODE_MAX_OUTPUT_TOKENS=4096 claude'") ||
		strings.Contains(result.Stdout+result.Stderr, "FAKE_SECRET") {
		t.Fatalf("login probe failed to classify output: %v", err)
	}
}
