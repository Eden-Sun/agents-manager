package tools

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/hostauth"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

func TestDetectionAndAliasPollShareTheRejectionSnapshot(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX login-shell probe (/bin/sh) has no Windows equivalent; the local probe uses winenv")
	}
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
	if runtime.GOOS == "windows" {
		t.Skip("POSIX login-shell probe (/bin/sh) has no Windows equivalent; the local probe uses winenv")
	}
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

func TestDetectionSkipsRejectedRemoteFallback(t *testing.T) {
	const host = "box"
	ctx := t.Context()
	exec := newScriptedExec(func(string) string {
		return probeOut + "AM_ALIAS_BLOCKED cc1\nAM_ALIAS_END\n"
	})
	auth := &fakeAuth{current: true, claimable: true, home: t.TempDir()}
	cfg := []Identity{
		{Name: "cc1", Kind: "claude", Env: map[string]string{"FIXTURE_TOKEN": "FAKE_VALUE"}},
		{Name: "cc2", Kind: "claude"},
	}
	d := localDeps(exec, auth, cfg)
	got, err := Detect(ctx, d, host, fence(host))
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := got.Tools.Identities["cc1"]; ok {
		t.Error("rejected identity was detected")
	}
	if _, ok := got.Tools.Identities["cc2"]; !ok {
		t.Error("available identity was skipped")
	}
	RecheckIdentityLogin(ctx, d, host, "cc1", fence(host))
	if exec.ran("FIXTURE_TOKEN") != 0 {
		t.Error("recheck executed with rejected identity")
	}
}

func TestDetectionKeepsToolResultsWhenPythonIsMissing(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX login-shell probe (/bin/sh) has no Windows equivalent; the local probe uses winenv")
	}
	const host = "box"
	home := t.TempDir()
	bin := t.TempDir()
	for _, name := range []string{"tail", "head", "tr", "date"} {
		path, err := exec.LookPath(name)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(path, filepath.Join(bin, name)); err != nil {
			t.Fatal(err)
		}
	}
	shell := filepath.Join(home, "login")
	writeExec(t, shell, "#!/bin/sh\nif [ \"$2\" = alias ]; then printf \"alias cc1='claude'\\n\"; fi\n")
	cli := filepath.Join(bin, "claude")
	writeExec(t, cli, "#!/bin/sh\nprintf 'claude fixture-version\\n'\n")
	if err := os.Mkdir(filepath.Join(home, ".claude"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, ".claude", ".credentials.json"), []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	auth := &fakeAuth{current: true, claimable: true, home: home}
	cfg := []Identity{{Name: "cc1", Kind: "claude"}}
	d := localDeps(newShellExec(t, shell, bin, home), auth, cfg)
	ctx := t.Context()
	if !d.Cache.Publish(ctx, auth, host, HostTools{UnsyncableAliases: []string{"cc1"}}, fence(host)) {
		t.Fatal("could not seed alias snapshot")
	}
	got, err := Detect(ctx, d, host, fence(host))
	if err != nil {
		t.Fatal(err)
	}
	info := got.Tools.Tools["claude"]
	if !eqStr(info.Path, &cli) || !eqStr(info.Version, strp("claude fixture-version")) || !eqBool(info.LoggedIn, boolp(true)) {
		t.Errorf("tool results were lost: %+v", info)
	}
	if !slices.Equal(got.Tools.UnsyncableAliases, []string{"cc1"}) || aliasProbeComplete(got.ProbeOut) {
		t.Error("incomplete probe did not preserve the rejection snapshot")
	}
	if _, ok := got.Tools.Identities["cc1"]; ok {
		t.Error("incomplete probe restored a rejected identity")
	}
}
