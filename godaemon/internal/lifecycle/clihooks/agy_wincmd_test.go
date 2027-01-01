//go:build unix

package clihooks

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/agy"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/setup"
)

func windowsAgy(t *testing.T, answer func(payload string) (string, error)) agyEnv {
	t.Helper()
	old := agyOnWindows
	agyOnWindows = true
	t.Cleanup(func() { agyOnWindows = old })
	e := newAgy(t)
	e.a.Exe = filepath.Join(e.a.DataDir, "agents-managerd.exe")
	mustWrite(t, e.a.Exe, "x")
	e.a.Short = func(string) string { return `C:\SHORT~1\AGENTS~1.EXE` }
	e.a.Probe = func(_ context.Context, _ string, _ map[string]string, stdin string) (string, error) {
		return answer(stdin)
	}
	return e
}

func goodGuard(payload string) (string, error) {
	if strings.Contains(payload, "kill") {
		return `{"decision":"deny"}`, nil
	}
	return "", nil
}

func TestWindowsAgyHooksCallTheExeDirectlyAndReplaceTheShEntry(t *testing.T) {
	e := windowsAgy(t, goodGuard)
	hooks := agy.HooksPath(e.home)
	other := `"theirs": {` + "\n" + `    "enabled": true` + "\n" + `  }`
	seed, _, err := agy.HooksMergeGuarded("{\n  "+other+"\n}", "agents-manager", "/old/agy-hook.sh")
	if err != nil {
		t.Fatal(err)
	}
	mustWrite(t, hooks, seed)
	mustWrite(t, e.a.dispatcher(), "#!/bin/sh\n")
	before := seed[strings.Index(seed, `"theirs"`):]
	if _, err := e.a.InstallAt(e.ctx, e.home); err != nil {
		t.Fatal(err)
	}
	got := mustRead(t, hooks)
	if strings.Contains(got, "agy-hook.sh") || !strings.HasSuffix(got, before) {
		t.Fatalf("hooks.json: %s", got)
	}
	if _, err := os.Stat(e.a.dispatcher()); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the sh dispatcher stayed: %v", err)
	}
	command := WindowsAgyCommand(`C:\SHORT~1\AGENTS~1.EXE`, e.a.DataDir, "", "PreToolUse")
	if !strings.Contains(strings.ReplaceAll(got, `\\`, `\`), command) || strings.ContainsAny(command, `"'`) {
		t.Fatalf("command not written as probed: %s", got)
	}
	if s := mustRead(t, filepath.Join(e.a.DataDir, agy.WindowsSettingsFile)); !strings.Contains(s, "agy-dispatch state") {
		t.Fatalf("statusline settings: %s", s)
	}
}

func TestWindowsAgyWithoutAShortNameNeedsAQuoteCapableAgy(t *testing.T) {
	for version, allowed := range map[string]bool{"1.5.7": false, "": false, "nonsense": false, "1.5.8": true, "1.6.7": true, "2.0.0": true} {
		e := windowsAgy(t, goodGuard)
		e.a.Short = func(path string) string { return path + " x" }
		e.a.Version = func(context.Context) string { return version }
		_, err := e.a.InstallAt(e.ctx, e.home)
		if (err == nil) != allowed || (err != nil && !strings.Contains(err.Error(), "update agy")) {
			t.Errorf("agy %q: %v", version, err)
		}
		if allowed && !strings.Contains(mustRead(t, agy.HooksPath(e.home)), `\"`+e.a.Exe+`\" hook agy-dispatch`) {
			t.Errorf("agy %q: the program is not quoted", version)
		}
	}
}

func TestWindowsAgyGuardGetsOneRetry(t *testing.T) {
	calls := 0
	e := windowsAgy(t, func(payload string) (string, error) {
		calls++
		if calls == 1 {
			return "", errors.New("cold")
		}
		return goodGuard(payload)
	})
	if _, err := e.a.InstallAt(e.ctx, e.home); err != nil || calls != 3 {
		t.Fatalf("calls=%d err=%v", calls, err)
	}
}

func TestWindowsAgyStartIsRefusedWithoutAWorkingGuard(t *testing.T) {
	for name, answer := range map[string]func(string) (string, error){
		"denies everything": func(string) (string, error) { return `{"decision":"deny"}`, nil },
		"allows everything": func(string) (string, error) { return "", nil },
		"does not run":      func(string) (string, error) { return "", errors.New("timeout") },
	} {
		e := windowsAgy(t, answer)
		if _, err := e.a.InstallAt(e.ctx, e.home); err == nil {
			t.Errorf("%s: the start was allowed", name)
		}
		if _, err := os.Stat(agy.HooksPath(e.home)); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("%s: hooks.json written", name)
		}
	}
	e := windowsAgy(t, goodGuard)
	e.a.Exe = filepath.Join(e.a.DataDir, "gone.exe")
	if _, err := e.a.InstallAt(e.ctx, e.home); err == nil {
		t.Error("missing program: the start was allowed")
	}
}

func TestWindowsRetiresOnlyItsOwnGrokHookFile(t *testing.T) {
	old := grokOnWindows
	t.Cleanup(func() { grokOnWindows = old })
	grokOnWindows = false
	g := Grok{FS: newAgy(t).a.FS, DataDir: t.TempDir(), Exe: "/opt/agm/agents-managerd"}
	home := t.TempDir()
	ctx := context.Background()
	if _, err := g.InstallLocal(ctx, nil, home); err != nil {
		t.Fatal(err)
	}
	path := g.HooksPath(setup.GrokHome(nil, home))
	grokOnWindows = true
	if _, err := g.InstallLocal(ctx, nil, home); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("our hook file stayed: %v", err)
	}
	theirs := `{"hooks":{"Stop":[{"hooks":[{"type":"command","command":"their.exe"}]}]}}`
	mustWrite(t, path, theirs)
	if _, err := g.InstallLocal(ctx, nil, home); err != nil || mustRead(t, path) != theirs {
		t.Fatalf("someone else's hooks changed: %v %s", err, mustRead(t, path))
	}
}
