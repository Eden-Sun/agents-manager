//go:build unix

package clihooks

import (
	"context"
	"encoding/base64"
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

func TestWindowsAgyHooksRunThePowerShellGuardAndReplaceTheShEntry(t *testing.T) {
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
	command := WindowsAgyCommand(e.a.Exe, e.a.DataDir, "", "PreToolUse")
	if !strings.Contains(got, command) || strings.ContainsAny(command, `"'`) || len(command) > 8000 {
		t.Fatalf("command (%d bytes) not written as probed", len(command))
	}
	raw, err := base64.StdEncoding.DecodeString(command[strings.LastIndex(command, " ")+1:])
	if err != nil || len(raw) == 0 {
		t.Fatal(err)
	}
	if s := mustRead(t, filepath.Join(e.a.DataDir, agy.WindowsSettingsFile)); !strings.Contains(s, "-EncodedCommand") {
		t.Fatalf("statusline settings: %s", s)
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

func TestPowerShellLiteralsDoubleEveryQuoteCharacter(t *testing.T) {
	if got := psLiteral("a'b’c"); got != "'a''b’’c'" {
		t.Fatalf("got %s", got)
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
