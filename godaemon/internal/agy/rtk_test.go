package agy

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func fakeRtk(t *testing.T, dir, body string) string {
	t.Helper()
	p := filepath.Join(dir, "rtk")
	if err := os.WriteFile(p, []byte("#!/bin/sh\n"+body+"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	return p
}

func rtkPayload(name, command string) map[string]any {
	return map[string]any{"hookEventName": "PreToolUse", "toolCall": map[string]any{"name": name, "args": map[string]any{"CommandLine": command, "Cwd": "/tmp"}}}
}

func TestAChangedCommandBecomesAnOverwriteAndTheRestIsLeftAlone(t *testing.T) {
	out, ok := RewriteDecision(rtkPayload("run_command", "git status"), func(string) (string, bool) { return "rtk git status", true })
	if !ok {
		t.Fatal("no decision")
	}
	var v map[string]any
	if err := json.Unmarshal([]byte(out), &v); err != nil {
		t.Fatal(err)
	}
	if v["decision"] != "allow" || v["overwrite"].(map[string]any)["CommandLine"] != "rtk git status" {
		t.Errorf("decision = %s", out)
	}
	if _, ok := RewriteDecision(rtkPayload("run_command", "git status"), func(string) (string, bool) { return "git status", true }); ok {
		t.Error("same command rewrote")
	}
	if _, ok := RewriteDecision(rtkPayload("run_command", "ls"), func(string) (string, bool) { return "", false }); ok {
		t.Error("failed rewrite decided")
	}
	if _, ok := RewriteDecision(rtkPayload("view_file", "git status"), func(string) (string, bool) { panic("not a shell tool") }); ok {
		t.Error("non-shell tool rewritten")
	}
	if _, ok := RewriteDecision(map[string]any{"toolCall": map[string]any{"name": "run_command", "args": map[string]any{}}}, func(string) (string, bool) { panic("no command") }); ok {
		t.Error("no command")
	}
	if _, ok := RewriteDecision(rtkPayload("run_command", "  "), func(string) (string, bool) { panic("blank") }); ok {
		t.Error("blank")
	}
}

func TestTheRealRtkRunnerPrintsTheRewriteAndFailsOpen(t *testing.T) {
	d := t.TempDir()
	ok := fakeRtk(t, d, `[ "$1" = rewrite ] && printf 'rtk %s\n' "$2" && exit 3`)
	if out, got := RunRtkRewrite(ok, "git status", 2*time.Second); !got || out != "rtk git status" {
		t.Errorf("rewrite = %q, %v", out, got)
	}
	none := fakeRtk(t, d, "exit 1")
	if _, got := RunRtkRewrite(none, "ls", 2*time.Second); got {
		t.Error("exit 1 rewrote")
	}
	slow := fakeRtk(t, d, "sleep 5; echo rtk x")
	started := time.Now()
	if _, got := RunRtkRewrite(slow, "x", 200*time.Millisecond); got {
		t.Error("slow rewrote")
	}
	if time.Since(started) >= 2*time.Second {
		t.Error("逾時要很快放行")
	}
	if _, got := RunRtkRewrite("/nonexistent/rtk", "x", time.Second); got {
		t.Error("missing binary rewrote")
	}
}

func TestOnlyAnEnabledHostWithAnExistingRtkRewrites(t *testing.T) {
	d := t.TempDir()
	text := `{"hookEventName":"PreToolUse","toolCall":{"name":"run_command","args":{"CommandLine":"git status"}}}`
	if _, ok := PreToolUseDecision(d, text); ok {
		t.Error("没有啟用檔：不改寫")
	}
	rtk := fakeRtk(t, d, `printf 'rtk %s\n' "$2"`)
	if err := os.WriteFile(filepath.Join(d, EnableFile), []byte(rtk), 0o600); err != nil {
		t.Fatal(err)
	}
	out, ok := preToolUseDecisionWith(d, text, 10*time.Second)
	if !ok || !strings.Contains(out, "rtk git status") {
		t.Errorf("enabled = %q, %v", out, ok)
	}
	if err := os.WriteFile(filepath.Join(d, EnableFile), []byte("relative/rtk"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, ok := PreToolUseDecision(d, text); ok {
		t.Error("相對路徑不收")
	}
	if err := os.WriteFile(filepath.Join(d, EnableFile), []byte("/nonexistent/rtk"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, ok := PreToolUseDecision(d, text); ok {
		t.Error("rtk 不在：放行")
	}
	if _, ok := PreToolUseDecision(d, "not json"); ok {
		t.Error("bad json")
	}
}
