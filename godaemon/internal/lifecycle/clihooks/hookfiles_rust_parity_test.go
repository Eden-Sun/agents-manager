package clihooks

import (
	"os"
	"runtime"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/agy"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/codexhook"
)

func rustHookFile(t *testing.T, name, data string) string {
	t.Helper()
	b, err := os.ReadFile("testdata/rust/" + name)
	if err != nil {
		t.Fatal(err)
	}
	return strings.ReplaceAll(string(b), "{DATA}", data)
}

func TestFreshHookFilesMatchTheRustRenderingByteForByte(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Rust byte-for-byte rendering is the Unix rendering; Windows codex hooks use a PowerShell command (WP6)")
	}
	const data = "/var/lib/am"

	out, err := codexhook.MergeHooksJSON("", LocalStopCommand(data))
	if err != nil || out.MergedJSON == nil {
		t.Fatalf("codex: %v", err)
	}
	if *out.MergedJSON != rustHookFile(t, "codex_hooks_fresh.json", data) {
		t.Fatalf("codex hooks.json differs:\n%s", *out.MergedJSON)
	}

	if got := GrokHooksMergedLocal(nil, data+"/grok-hook.sh"); got != rustHookFile(t, "grok_local_hooks_fresh.json", data) {
		t.Fatalf("grok hooks.json differs:\n%s", got)
	}

	hooks, _, err := agy.HooksMergeGuarded("", "agents-manager", data+"/agy-hook.sh")
	if err != nil {
		t.Fatal(err)
	}
	if hooks != rustHookFile(t, "agy_hooks_fresh.json", data) {
		t.Fatalf("agy hooks.json differs:\n%s", hooks)
	}
}

func TestRemoteGrokHooksMatchTheRustRenderingByteForByte(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Rust byte-for-byte rendering is the Unix rendering; Grok hooks are not installed on Windows")
	}
	got := GrokHooksMergedRemote(nil, "/h/.config/agents-manager/grok-hook.sh", "'/h/.config/agents-manager/kill-guard.sh' grok")
	if got != rustHookFile(t, "grok_remote_hooks_fresh.json", "") {
		t.Fatalf("remote grok hooks.json differs from the Rust rendering:\n%s", got)
	}
}
