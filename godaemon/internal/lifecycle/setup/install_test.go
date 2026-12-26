package setup

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/hosts"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/serdejson"
)

func inject(t *testing.T, h *harness, kind string, remote bool, env map[string]string) []string {
	t.Helper()
	project := localProject()
	if remote {
		project = boxProject()
	}
	args, err := h.InjectedArgs(t.Context(), testBot(kind), project, env)
	if err != nil {
		t.Fatal(err)
	}
	return args
}

func TestInjectedArgsLocalClaude(t *testing.T) {
	h := newHarness(t, "")
	args := inject(t, h, "claude", false, nil)
	path := filepath.Join(h.Meta.DataDir(), "bots", "b", "claude-settings.json")
	argsAre(t, args, "--dangerously-skip-permissions", "--settings", path, "--verbose")
	if modeOf(t, path) != 0o600 || modeOf(t, filepath.Dir(path)) != 0o700 {
		t.Fatal("modes")
	}
	var v map[string]any
	if err := json.Unmarshal([]byte(read(t, path)), &v); err != nil {
		t.Fatal(err)
	}
	contains(t, jsonAt(t, v, "hooks", "Stop", 0, "hooks", 0, "command").(string), "hook claude --bot b --port 7791")
	contains(t, jsonAt(t, v, "statusLine", "command").(string), "statusline --bot b")
	if jsonAt(t, v, "hooks", "PreToolUse") == nil || jsonAt(t, v, "hooks", "Interrupt") != nil {
		t.Fatal("kill guard on, interrupt off")
	}
}

func TestInjectedArgsWithoutHooksAndUnknownKind(t *testing.T) {
	h := newHarness(t, "")
	b := testBot("claude")
	b.InjectHooks = 0
	args, err := h.InjectedArgs(t.Context(), b, localProject(), nil)
	if err != nil {
		t.Fatal(err)
	}
	argsAre(t, args, "--dangerously-skip-permissions")
	if _, err := h.InjectedArgs(t.Context(), testBot("nope"), localProject(), nil); err == nil {
		t.Fatal("unknown kind")
	}
}

const cagedSeed = `INSERT INTO shared_bots (bot_id,profile,workspace,created_at) VALUES ('b','restricted','/cage','t0');`

func TestInjectedArgsForACagedBot(t *testing.T) {
	h := newHarness(t, cagedSeed)
	b := testBot("claude")
	args, err := h.InjectedArgs(t.Context(), b, localProject(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(args) != 3 || args[0] != "--settings" {
		t.Fatal("a caged bot gets no permission flag:", args)
	}
	contains(t, read(t, args[1]), `"caged": "/cage"`)
	if _, err := h.InjectedArgs(t.Context(), testBot("codex"), localProject(), nil); err == nil {
		t.Fatal("only claude may be caged")
	}
	h.exec.handler = replies(func(string) (string, error) { return "AM_INSTALLED\n", nil })
	if _, err := h.InjectedArgs(t.Context(), b, boxProject(), nil); err != nil {
		t.Fatal(err)
	}
	data := h.share.written["/home/remote/.config/agents-manager/bots/b/claude-settings.json"]
	contains(t, string(data), `"caged": "/cage"`)
}

func TestInjectedArgsLocalCodexStopHook(t *testing.T) {
	h := newHarness(t, "")
	home := filepath.Join(h.home, ".codex")
	legacy := `notify=["/fake/agents-managerd-go","hook","codex","--bot","b","--port","7791","--data-dir",` + mustJSON(t, h.Meta.DataDir()) + `]`
	argsAre(t, inject(t, h, "codex", false, nil)[1:], "-c", legacy)
	equal(t, h.codex.log, []string{"lock local " + home, "observe " + home, "reconcile drop", "unlock local"})
	h.cfg.SetSnapshot(ports.ConfigSnapshot{Codex: ports.CodexConfig{StopHook: true}})
	h.codex.log = nil
	argsAre(t, inject(t, h, "codex", false, nil)[1:], "-c", legacy)
	equal(t, h.codex.log, []string{"lock local " + home, "observe " + home, "install " + home, "reconcile keep", "unlock local"})
	h.codex.trusted, h.codex.log = true, nil
	argsAre(t, inject(t, h, "codex", false, nil)[1:], "-c", "notify=[]")
	equal(t, h.codex.log, []string{"lock local " + home, "observe " + home, "install " + home, "unlock local"})
	h.codex.installErr = errors.New("unavailable")
	h.codex.reconcileErr = errors.New("still unavailable")
	argsAre(t, inject(t, h, "codex", false, nil)[1:], "-c", legacy)
	h.codex.log = nil
	argsAre(t, inject(t, h, "codex", false, map[string]string{"CODEX_HOME": "relative"})[1:], "-c", legacy)
	if len(h.codex.log) != 0 {
		t.Fatal(h.codex.log)
	}
}

func TestInjectedArgsRemoteCodexStopHook(t *testing.T) {
	h := newHarness(t, "")
	h.exec.handler = replies(func(string) (string, error) { return "AM_INSTALLED\n", nil })
	legacy := `notify=["/home/remote/.config/agents-manager/bots/b/hook.sh","codex","b","-"]`
	command := "'/home/remote/.config/agents-manager/codex-hook.sh'"
	argsAre(t, inject(t, h, "codex", true, nil)[1:], "-c", legacy)
	equal(t, h.codex.log, []string{"observe-remote /home/remote/.codex .config/agents-manager", "lock box /home/remote/.codex", "reconcile-remote /home/remote/.codex " + command + " drop", "unlock box"})
	h.cfg.SetSnapshot(ports.ConfigSnapshot{Codex: ports.CodexConfig{StopHook: true}})
	h.codex.log = nil
	argsAre(t, inject(t, h, "codex", true, nil)[1:], "-c", legacy)
	contains(t, strings.Join(h.codex.log, "\n"), "install-remote /home/remote/.codex", command+" keep")
	h.codex.trusted, h.codex.log = true, nil
	argsAre(t, inject(t, h, "codex", true, nil)[1:], "-c", "notify=[]")
	if strings.Contains(strings.Join(h.codex.log, "\n"), "reconcile") {
		t.Fatal(h.codex.log)
	}
}

func TestInjectedArgsGrokAndAgy(t *testing.T) {
	h := newHarness(t, "")
	argsAre(t, inject(t, h, "grok", false, nil), "--always-approve")
	h.cli.agyErr = errors.New("no hooks")
	if _, err := h.InjectedArgs(t.Context(), testBot("agy"), localProject(), nil); err == nil || !strings.Contains(err.Error(), "refusing to start agy bot") || !errors.Is(err, h.cli.agyErr) {
		t.Fatalf("a local agy bot must not start without its kill guard: %v", err)
	}
	h.cli.grokErr = errors.New("grok failed")
	if _, err := h.InjectedArgs(t.Context(), testBot("grok"), localProject(), nil); err == nil {
		t.Fatal("a grok install failure stops the start")
	}
	h.exec.handler = replies(func(s string) (string, error) {
		switch {
		case strings.Contains(s, "AM_GROK_INSTALLED"):
			return "AM_GROK_INSTALLED\n", nil
		case strings.Contains(s, "AM_GROK_MISSING"):
			return "AM_GROK_MISSING\n", nil
		}
		return "AM_INSTALLED\n", nil
	})
	inject(t, h, "grok", true, nil)
	if _, err := h.InjectedArgs(t.Context(), testBot("agy"), boxProject(), nil); err == nil || !strings.Contains(err.Error(), "refusing to start agy bot") || !errors.Is(err, h.cli.agyErr) {
		t.Fatalf("a remote agy bot must not start without its kill guard: %v", err)
	}
	equal(t, h.guard.started, []string{"grok"})
	h.cli.agyErr = nil
	remote := inject(t, h, "agy", true, nil)
	equal(t, h.guard.started, []string{"grok", "agy"})
	argsAre(t, remote[:3], "--dangerously-skip-permissions", "--no-server", "--settings")
	contains(t, remote[3], `"command":"'/home/remote/`+h.remoteRoot()+`/agy-hook.sh' state"`)
	local := inject(t, h, "agy", false, nil)
	contains(t, local[3], `"command":"'`+filepath.Join(h.Meta.DataDir(), "agy-hook.sh")+`' state"`)
}

func TestRemoteInstallRequiresItsConfirmationAndAValidBotID(t *testing.T) {
	h := newHarness(t, "")
	h.exec.handler = replies(func(string) (string, error) { return "partial\n", nil })
	if _, err := h.InjectedArgs(t.Context(), testBot("claude"), boxProject(), nil); err == nil || !strings.Contains(err.Error(), "did not confirm") {
		t.Fatal(err)
	}
	box, _ := h.hosts.Lookup(t.Context(), "box")
	bad := testBot("claude")
	bad.ID = "../x"
	if _, err := h.installRemoteHook(t.Context(), box, bad, "Asia/Taipei", false, ""); err == nil || !strings.Contains(err.Error(), "invalid bot id") {
		t.Fatal(err)
	}
}

func TestRemoteInstallTightensTheBotDirAndRepairsOldModes(t *testing.T) {
	h := newHarness(t, "")
	h.hosts.homes["box"] = h.home
	h.exec.handler = shellRun()
	box, _ := h.hosts.Lookup(t.Context(), "box")
	dir := filepath.Join(h.home, ".config/agents-manager/bots/b")
	spool := filepath.Join(dir, "hook-spool.jsonl")
	write(t, spool, "{}\n", 0o644)
	if err := os.Chmod(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	p, err := h.installRemoteHook(t.Context(), box, testBot("claude"), "Asia/Taipei", false, "")
	if err != nil {
		t.Fatal(err)
	}
	if p.Dir != dir || modeOf(t, dir) != 0o700 || modeOf(t, p.HookSH) != 0o700 || modeOf(t, p.Settings) != 0o600 || modeOf(t, spool) != 0o600 || modeOf(t, p.KillGuard) != 0o700 {
		t.Fatal("modes")
	}
	if read(t, spool) != "{}\n" || read(t, filepath.Join(dir, "guard.sig")) != "sig-1" {
		t.Fatal("content")
	}
}

func grokHarness(t *testing.T) (*harness, Host, string) {
	t.Helper()
	h := newHarness(t, "")
	h.hosts.homes["box"] = h.home
	h.exec.handler = shellRun("HOME=" + h.home)
	h.cli.merge = func(existing *string, dispatcher, guard string) string {
		if existing != nil {
			return strings.TrimRight(*existing, "\n") + " "
		}
		return `{"installed":true}`
	}
	box, _ := h.hosts.Lookup(t.Context(), "box")
	return h, box, filepath.Join(h.home, ".grok", "hooks")
}

func TestRemoteGrokInstallPublishesPrivatelyAndMergesTheExistingFile(t *testing.T) {
	h, box, hooks := grokHarness(t)
	if err := os.MkdirAll(hooks, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(hooks, 0o777); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(hooks, GrokHooksFile)
	var seen *string
	h.cli.merge = func(existing *string, dispatcher, guard string) string {
		seen = existing
		contains(t, dispatcher, GrokDispatchSH)
		contains(t, guard, "kill-guard.sh' grok")
		return `{"merged":true}`
	}
	write(t, path, `{"user_note":"keep me"}`, 0o644)
	changed, err := h.installRemoteGrokHook(t.Context(), box, map[string]string{})
	if err != nil || !changed {
		t.Fatal(changed, err)
	}
	if seen == nil || *seen != `{"user_note":"keep me"}` {
		t.Fatal(seen)
	}
	dispatcher := filepath.Join(h.home, ".config/agents-manager", GrokDispatchSH)
	if modeOf(t, hooks) != 0o700 || modeOf(t, path) != 0o600 || modeOf(t, dispatcher) != 0o700 || strings.TrimSpace(read(t, path)) != `{"merged":true}` {
		t.Fatal("published")
	}
	changed, err = h.installRemoteGrokHook(t.Context(), box, map[string]string{})
	if err != nil || changed {
		t.Fatal("second install is unchanged", changed, err)
	}
}

func TestRemoteGrokInstallRefusesADirectoryAtTheHooksFile(t *testing.T) {
	h, box, hooks := grokHarness(t)
	if err := os.MkdirAll(filepath.Join(hooks, GrokHooksFile), 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := h.installRemoteGrokHook(t.Context(), box, map[string]string{}); err == nil {
		t.Fatal("directory accepted")
	}
}

func TestRemoteGrokReaderCapsGrowthAfterTheSizeCheck(t *testing.T) {
	hooks := t.TempDir()
	path := filepath.Join(hooks, GrokHooksFile)
	write(t, path, "{}\n", 0o600)
	script := "stat() { command stat \"$@\"; rc=$?; case \"$*\" in *\"%d %i %h %s /dev/fd/3\"*) dd if=/dev/zero bs=300000 count=1 >> " +
		hosts.SHQuote(path) + " 2>/dev/null;; esac; return \"$rc\"; }\n" + remoteGrokReadScript(hooks, GrokHooksFile)
	out, err := exec.Command("/bin/sh", "-c", script).Output()
	if err != nil {
		t.Fatal(err)
	}
	marker, body, _ := strings.Cut(string(out), "\n")
	data, err := base64.StdEncoding.DecodeString(strings.Join(strings.Fields(body), ""))
	if marker != "AM_GROK_FILE" || err != nil || len(data) > 262_145 || len(data) < 4 {
		t.Fatal(marker, len(data), err)
	}
}

func TestHerdrSkillOutputTimesOutAndReportsFailures(t *testing.T) {
	h := newHarness(t, "")
	h.exec.handler = func(string, string, []byte) (ports.ExecResult, error) {
		return ports.ExecResult{}, context.DeadlineExceeded
	}
	if _, err := h.herdrSkillOutput(t.Context(), 300*time.Millisecond); err == nil || !strings.Contains(err.Error(), "逾時（0.3s）") {
		t.Fatal(err)
	}
	h.exec.handler = func(string, string, []byte) (ports.ExecResult, error) {
		return ports.ExecResult{ExitCode: 3, Stderr: "boom\n"}, nil
	}
	if _, err := h.herdrSkillOutput(t.Context(), time.Minute); err == nil || !strings.Contains(err.Error(), "failed: boom") {
		t.Fatal(err)
	}
}

func TestInstallHerdrSkill(t *testing.T) {
	h := newHarness(t, "")
	raw := "---\nname: herdr\ndescription: \"old\"\n---\nbody\n"
	h.exec.handler = replies(func(s string) (string, error) {
		if strings.Contains(s, "AM_SKILL_OK") {
			return "AM_SKILL_OK\n", nil
		}
		return raw, nil
	})
	h.InstallHerdrSkill(t.Context(), testBot("codex"), localProject(), nil)
	if len(h.exec.calls) != 0 {
		t.Fatal("claude only")
	}
	h.InstallHerdrSkill(t.Context(), testBot("claude"), localProject(), nil)
	path := filepath.Join(h.home, ".claude/skills/herdr/SKILL.md")
	if read(t, path) != HerdrSkillDoc(raw) || modeOf(t, path) != 0o644 {
		t.Fatal("local skill")
	}
	custom := filepath.Join(h.dir, "cc")
	h.InstallHerdrSkill(t.Context(), testBot("claude"), localProject(), map[string]string{"CLAUDE_CONFIG_DIR": custom})
	if read(t, filepath.Join(custom, "skills/herdr/SKILL.md")) != HerdrSkillDoc(raw) {
		t.Fatal("config dir")
	}
	h.exec.calls = nil
	h.InstallHerdrSkill(t.Context(), testBot("claude"), boxProject(), nil)
	if len(h.exec.calls) != 2 {
		t.Fatal(h.exec.calls)
	}
	contains(t, h.exec.calls[1], "D='/home/remote/.claude/skills/herdr'", "## AG Man 規則")
}

func TestInstallShim(t *testing.T) {
	h := newHarness(t, "")
	var names []string
	h.InstallLocalShim = func(_ context.Context, botDir string, n []string) (string, error) {
		names = append(names, strings.Join(n, "+"))
		if n[0] != "herdr" {
			return "", errors.New("optional shim missing")
		}
		return botDir + "/bin", nil
	}
	dir, ok := h.InstallShim(t.Context(), testBot("claude"), localProject())
	if !ok || dir != filepath.Join(h.Meta.DataDir(), "bots/b/bin") {
		t.Fatal(dir, ok)
	}
	equal(t, names, []string{"herdr+agm", "cargo", "pkill+killall", "bun+bunx"})
	h.hosts.homes["box"] = h.home
	h.exec.handler = shellRun("HOME=" + h.home)
	dir, ok = h.InstallShim(t.Context(), testBot("claude"), boxProject())
	if !ok || dir != filepath.Join(h.home, ".config/agents-manager/bots/b/bin") {
		t.Fatal(dir, ok)
	}
	for _, name := range []string{"herdr", "agm"} {
		if modeOf(t, filepath.Join(dir, name))&0o100 == 0 {
			t.Fatal(name)
		}
	}
	unknown := localProject()
	unknown.Host = "gone"
	if _, ok := h.InstallShim(t.Context(), testBot("claude"), unknown); ok {
		t.Fatal("unknown host")
	}
}

func TestMarshalStringsKeepsRustEscaping(t *testing.T) {
	got, err := marshalStrings([]string{"<a&b>", "x "})
	if err != nil || got != "[\"<a&b>\",\"x \"]" {
		t.Fatal(got, err)
	}
	var back []string
	if err := serdejson.UnmarshalString(got, &back); err != nil || len(back) != 2 {
		t.Fatal(err)
	}
}

func TestRemoteHookInstallWritesAtomicallyAndSkipsUnchanged(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX sh test")
	}
	h := newHarness(t, "")
	h.hosts.homes["box"] = h.home
	h.exec.handler = shellRun()
	box, _ := h.hosts.Lookup(t.Context(), "box")
	bot := testBot("claude")

	p, err := h.installRemoteHook(t.Context(), box, bot, "Asia/Taipei", false, "run-1")
	if err != nil {
		t.Fatalf("first install: %v", err)
	}
	if modeOf(t, p.HookSH) != 0o700 || modeOf(t, p.Settings) != 0o600 {
		t.Fatalf("modes: hook=%o settings=%o", modeOf(t, p.HookSH), modeOf(t, p.Settings))
	}

	oldTime := time.Now().Add(-2 * time.Minute).Truncate(time.Second)
	for _, f := range []string{p.HookSH, p.Settings} {
		if err := os.Chtimes(f, oldTime, oldTime); err != nil {
			t.Fatal(err)
		}
	}
	hookBefore, err := os.Stat(p.HookSH)
	if err != nil {
		t.Fatal(err)
	}
	settingsBefore, err := os.Stat(p.Settings)
	if err != nil {
		t.Fatal(err)
	}

	if _, err := h.installRemoteHook(t.Context(), box, bot, "Asia/Taipei", false, "run-2"); err != nil {
		t.Fatalf("second install: %v", err)
	}
	hookAfter, err := os.Stat(p.HookSH)
	if err != nil {
		t.Fatal(err)
	}
	settingsAfter, err := os.Stat(p.Settings)
	if err != nil {
		t.Fatal(err)
	}
	if !os.SameFile(hookBefore, hookAfter) || !hookAfter.ModTime().Equal(hookBefore.ModTime()) {
		t.Fatalf("unchanged hook.sh was rewritten: before=%v after=%v", hookBefore.ModTime(), hookAfter.ModTime())
	}
	if !os.SameFile(settingsBefore, settingsAfter) || !settingsAfter.ModTime().Equal(settingsBefore.ModTime()) {
		t.Fatalf("unchanged claude-settings.json was rewritten: before=%v after=%v", settingsBefore.ModTime(), settingsAfter.ModTime())
	}

	if err := os.WriteFile(p.HookSH, []byte("stale\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	staleInfo, err := os.Stat(p.HookSH)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := h.installRemoteHook(t.Context(), box, bot, "Asia/Taipei", false, "run-3"); err != nil {
		t.Fatalf("update install: %v", err)
	}
	updatedInfo, err := os.Stat(p.HookSH)
	if err != nil {
		t.Fatal(err)
	}
	if os.SameFile(staleInfo, updatedInfo) {
		t.Fatal("hook.sh was overwritten in place instead of atomic rename")
	}
	if modeOf(t, p.HookSH) != 0o700 {
		t.Fatalf("updated hook.sh mode = %o, want 700", modeOf(t, p.HookSH))
	}

	if err := os.Remove(p.HookSH); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(p.HookSH, 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := h.installRemoteHook(t.Context(), box, bot, "Asia/Taipei", false, "run-4"); err == nil {
		t.Fatal("expected failure when hook.sh is a directory")
	}
	entries, err := os.ReadDir(p.Dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if strings.Contains(e.Name(), ".tmp.") {
			t.Fatalf("leftover temp file after failure: %s", e.Name())
		}
	}
}
