//go:build windows

package clihooks

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/localfs"
)

const standInGuard = `package main

import (
	"io"
	"os"
	"strings"
)

func main() {
	in, _ := io.ReadAll(os.Stdin)
	if strings.Contains(string(in), "kill") {
		os.Stdout.WriteString("{\"decision\":\"deny\"}")
	}
}
`

func TestWindowsAgyInstallAllowsAStart(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "with space ’and quote")
	exe := filepath.Join(dir, "agents-managerd.exe")
	source := filepath.Join(t.TempDir(), "main.go")
	if err := os.WriteFile(source, []byte(standInGuard), 0o600); err != nil {
		t.Fatal(err)
	}
	goTool := "go"
	build := exec.Command(goTool, "build", "-o", exe, source)
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build: %v\n%s", err, out)
	}
	a := Agy{FS: localfs.New(), DataDir: dir, Exe: exe}
	_, _ = runHookCommand(context.Background(), WindowsAgyCommand(exe, dir, "", "PreToolUse"), map[string]string{"AM_BOT_ID": ""}, "")
	if _, err := a.InstallAt(context.Background(), t.TempDir()); err != nil {
		t.Fatalf("agy start would be refused: %v", err)
	}
	ask := func(event, bot, stdin string) string {
		start := time.Now()
		out, err := runHookCommand(context.Background(), WindowsAgyCommand(exe, dir, "", event), map[string]string{"AM_BOT_ID": bot, "AM_HOOK_TOKEN": "t", "AM_PORT": "1", "AM_INSTANCE": ""}, stdin)
		t.Logf("%s for bot %q took %s", event, bot, time.Since(start))
		if err != nil {
			t.Fatalf("%s: %v", event, err)
		}
		return strings.TrimSpace(out)
	}
	if got := ask("PreToolUse", "", agyProbeBlocked); got != "" {
		t.Errorf("outside a pane PreToolUse = %q", got)
	}
	if got := ask("Stop", "", "{}"); got != "{}" {
		t.Errorf("outside a pane Stop = %q", got)
	}
	if got := ask("state", "b", "{}"); got != "" {
		t.Errorf("state = %q", got)
	}
	a.Exe = filepath.Join(dir, "gone.exe")
	out, err := runHookCommand(context.Background(), WindowsAgyCommand(a.Exe, dir, "", "PreToolUse"), map[string]string{"AM_BOT_ID": "b", "AM_HOOK_TOKEN": "t", "AM_INSTANCE": ""}, agyProbeQuiet)
	if err != nil || !strings.Contains(out, `"deny"`) {
		t.Errorf("a guard that cannot run must deny: %q %v", out, err)
	}
}
