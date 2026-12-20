//go:build unix

package clihooks

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/codexhook"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/hosts"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/localfs"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports/portstest"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/serdejson"
)

type codexEnv struct {
	ctx     context.Context
	c       Codex
	home    string
	command string
}

func newCodex(t *testing.T) codexEnv {
	t.Helper()
	dir := t.TempDir()
	home, data := filepath.Join(dir, "codex"), filepath.Join(dir, "data")
	if err := os.MkdirAll(home, 0o755); err != nil {
		t.Fatal(err)
	}
	return codexEnv{ctx: context.Background(), c: Codex{FS: localfs.New(), DataDir: data}, home: home, command: hosts.SHQuote(filepath.Join(data, CodexHookSH))}
}

func (e codexEnv) hooks() string  { return filepath.Join(e.home, "hooks.json") }
func (e codexEnv) config() string { return filepath.Join(e.home, "config.toml") }

func (e codexEnv) installLocal(t *testing.T) bool {
	t.Helper()
	trusted, err := e.c.InstallLocal(e.ctx, e.home)
	if err != nil {
		t.Fatal(err)
	}
	return trusted
}

func (e codexEnv) reconcile(t *testing.T, keep bool) (bool, error) {
	t.Helper()
	return e.c.ReconcileLocalKept(e.ctx, e.home, e.command, keep)
}

func TestLocalDispatchScriptGatesAndExec(t *testing.T) {
	script := LocalDispatchSH("/var/run/agents manager", "inst-slug")
	for _, want := range []string{
		"[ -n \"$AM_BOT_ID\" ] && [ -n \"$AM_HOOK_TOKEN\" ] || exit 0",
		"[ -z \"${AM_CHILD_OF:-}\" ] || exit 0",
		"[ -n \"$AM_DAEMON_EXE\" ] && [ -n \"$AM_PORT\" ] || exit 0",
		"[ \"${AM_INSTANCE:-}\" = 'inst-slug' ] || exit 0",
		"exec \"$AM_DAEMON_EXE\" hook codex --bot \"$AM_BOT_ID\" --port \"$AM_PORT\" --data-dir '/var/run/agents manager'",
	} {
		if !strings.Contains(script, want) {
			t.Fatalf("missing %q", want)
		}
	}
	for _, bad := range []string{"PAYLOAD", "head -c", "cat >/dev/null"} {
		if strings.Contains(script, bad) {
			t.Fatal(bad)
		}
	}
}

func TestRemoteDispatchScriptGatesAndExec(t *testing.T) {
	script := RemoteDispatchSH(".agents-manager/", "")
	for _, want := range []string{
		"[ -n \"$AM_BOT_ID\" ] && [ -n \"$AM_HOOK_TOKEN\" ] || exit 0",
		"[ -z \"${AM_CHILD_OF:-}\" ] || exit 0",
		"[ -z \"${AM_INSTANCE:-}\" ] || exit 0",
		"H=\"$HOME/.agents-manager/bots/$AM_BOT_ID/hook.sh\"",
		"exec \"$H\" codex \"$AM_BOT_ID\" -",
	} {
		if !strings.Contains(script, want) {
			t.Fatalf("missing %q", want)
		}
	}
	for _, bad := range []string{"PAYLOAD", "head -c", "cat >/dev/null"} {
		if strings.Contains(script, bad) {
			t.Fatal(bad)
		}
	}
}

func TestLocalDispatcherExecutionAndGates(t *testing.T) {
	dir := t.TempDir()
	disp, fake := filepath.Join(dir, "codex-hook.sh"), filepath.Join(dir, "fake-daemon.sh")
	writeExec(t, fake, "#!/bin/sh\nprintf '%s\\n' \"$*\" > \"$1.argv\"\ncat > \"$1.stdin\"\n")
	if err := WriteAtomic(context.Background(), localfs.New(), disp, LocalDispatchSH(dir, "main-inst"), 0o700); err != nil {
		t.Fatal(err)
	}
	run := func(stdin string, env ...string) (string, int) {
		c := exec.Command("/bin/sh", disp)
		c.Dir = dir
		c.Env = env
		c.Stdin = strings.NewReader(stdin)
		out, err := c.Output()
		code := 0
		if ee, ok := err.(*exec.ExitError); ok {
			code = ee.ExitCode()
		} else if err != nil {
			t.Fatal(err)
		}
		return string(out), code
	}
	if out, code := run("", "AM_HOOK_TOKEN=token"); code != 0 || out != "" || exists(filepath.Join(dir, "hook.argv")) {
		t.Fatal("no bot id: no-op")
	}
	if _, code := run("", "AM_BOT_ID=bot-1", "AM_HOOK_TOKEN=token", "AM_CHILD_OF=parent-bot"); code != 0 || exists(filepath.Join(dir, "hook.argv")) {
		t.Fatal("child pane: no-op")
	}
	if _, code := run("", "AM_BOT_ID=bot-1", "AM_HOOK_TOKEN=token", "AM_INSTANCE=other-inst"); code != 0 || exists(filepath.Join(dir, "hook.argv")) {
		t.Fatal("other instance: no-op")
	}
	payload := strings.Repeat("X", 200*1024)
	if out, code := run(payload, "AM_BOT_ID=bot-1", "AM_HOOK_TOKEN=token", "AM_INSTANCE=main-inst", "AM_DAEMON_EXE="+fake, "AM_PORT=7788"); code != 0 || out != "" {
		t.Fatal(code, out)
	}
	if argv := mustRead(t, filepath.Join(dir, "hook.argv")); !strings.Contains(argv, "hook codex --bot bot-1 --port 7788 --data-dir") {
		t.Fatal(argv)
	}
	if n := len(mustRead(t, filepath.Join(dir, "hook.stdin"))); n != 200*1024 {
		t.Fatal(n)
	}
}

func TestWriteRemoteDispatcherScriptInstallsAPrivateExecutable(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "installed", "codex-hook.sh")
	text := "#!/bin/sh\necho AM_CODEX_DISPATCH_EOF\nexit 0\n"
	out, err := exec.Command("sh", "-c", WriteRemoteDispatcherScript(target, text)).Output()
	if err != nil || !strings.Contains(string(out), "AM_CODEX_DISPATCH_OK") {
		t.Fatal(string(out), err)
	}
	if mustRead(t, target) != text || modeOf(t, target) != 0o700 {
		t.Fatal("content or mode")
	}
}

func TestInstallNeverRegistersAnUntrustedStopGroup(t *testing.T) {
	e := newCodex(t)
	config := "# user-owned\n[hooks.state.existing]\ntrusted_hash = 'fixture-only'\n"
	mustWrite(t, e.config(), config)
	initial := `{"hooks":{"Stop":[{"hooks":[{"command":"user-hook","type":"command"}]}]}}`
	mustWrite(t, e.hooks(), initial)
	if e.installLocal(t) {
		t.Fatal("install alone never reports trusted")
	}
	if mustRead(t, e.hooks()) != initial || mustRead(t, e.config()) != config {
		t.Fatal("no handler is registered before the user trusts it")
	}
	if !exists(filepath.Join(e.c.DataDir, CodexHookSH)) {
		t.Fatal("the dispatcher script is still written")
	}
}

func TestInstallAndTrustRegistersOnlyOurGroupAndTrustsExactlyThatHandler(t *testing.T) {
	e := newCodex(t)
	config := "# user-owned\n[projects.\"/x\"]\ntrust_level = \"trusted\"\n"
	mustWrite(t, e.config(), config)
	initial := `{"hooks":{"Stop":[{"hooks":[{"command":"user-hook","type":"command"}]}]}}`
	mustWrite(t, e.hooks(), initial)
	userGroup := path(readJSON(t, e.hooks()), "hooks", "Stop", 0)
	if err := e.c.InstallAndTrustLocal(e.ctx, e.home, codexhook.PolicyNone); err != nil {
		t.Fatal(err)
	}
	if !e.installLocal(t) {
		t.Fatal("the trusted handler reads as trusted")
	}
	merged := readJSON(t, e.hooks())
	if !sameValue(path(merged, "hooks", "Stop", 0), userGroup) || len(path(merged, "hooks", "Stop").([]any)) != 2 {
		t.Fatal("the user's own Stop group is untouched")
	}
	for _, event := range []string{"SessionStart", "UserPromptSubmit"} {
		groups := path(merged, "hooks", event).([]any)
		if len(groups) != 1 || path(groups, 0, "hooks", 0, "command") != e.command {
			t.Fatal(event, groups)
		}
	}
	if !strings.HasPrefix(mustRead(t, e.config()), config) {
		t.Fatal("everything the user wrote stays byte-identical")
	}
	if _, err := e.reconcile(t, false); err != nil {
		t.Fatal(err)
	}
	removed := readJSON(t, e.hooks())
	if len(path(removed, "hooks", "SessionStart").([]any)) != 0 || len(path(removed, "hooks", "UserPromptSubmit").([]any)) != 0 {
		t.Fatal(removed)
	}
	if !sameValue(path(removed, "hooks", "Stop", 0), userGroup) {
		t.Fatal(removed)
	}
}

func TestAFailedInstallAndTrustNeverLeavesAnUntrustedHandlerBehind(t *testing.T) {
	e := newCodex(t)
	if err := os.MkdirAll(e.hooks(), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := e.c.InstallAndTrustLocal(e.ctx, e.home, codexhook.PolicyNone); err == nil {
		t.Fatal("expected failure")
	}
	if st, err := e.c.StopHookStatus(e.ctx, e.home, e.command); err != nil || st != codexhook.StopNotInstalled {
		t.Fatalf("no untrusted handler is left registered: %v %v", st, err)
	}
}

func TestInstallLocalReportsTrustOnlyForTheExactUserRecordedHash(t *testing.T) {
	e := newCodex(t)
	key := e.hooks() + ":stop:0:0"
	mustWrite(t, e.config(), "[hooks.state.\""+key+"\"]\ntrusted_hash=\"sha256:stale\"\n")
	if e.installLocal(t) {
		t.Fatal("wrong hash is untrusted")
	}
	if err := os.Remove(e.config()); err != nil {
		t.Fatal(err)
	}
	if err := e.c.InstallAndTrustLocal(e.ctx, e.home, codexhook.PolicyNone); err != nil {
		t.Fatal(err)
	}
	if !e.installLocal(t) {
		t.Fatal("the exact recorded hash is trusted")
	}
	mustWrite(t, e.config(), "not = [valid")
	if e.installLocal(t) {
		t.Fatal("unparseable config is untrusted")
	}
}

func oursAndUserGroups(t *testing.T, command string) string {
	t.Helper()
	g := func(c string) map[string]any {
		return map[string]any{"hooks": []any{map[string]any{"type": "command", "command": c, "timeout": 5}}}
	}
	s, err := serdejson.MarshalSortedString(map[string]any{"hooks": map[string]any{"Stop": []any{g("user-first"), g(command), g("user-last")}}})
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func TestRemovingOurMiddleGroupKeepsLaterGroupsAndTheirTrustKeys(t *testing.T) {
	e := newCodex(t)
	mustWrite(t, e.hooks(), oursAndUserGroups(t, e.command))
	ourKey, laterKey := codexhook.StateKey(e.hooks(), "stop", 1), codexhook.StateKey(e.hooks(), "stop", 2)
	config := "[projects.\"/x\"]\ntrust_level = \"trusted\"\n[hooks.state.\"" + ourKey + "\"]\ntrusted_hash=\"" + codexhook.TrustHash("stop", e.command) + "\"\n[hooks.state.\"" + laterKey + "\"]\ntrusted_hash=\"sha256:user-last\"\n"
	mustWrite(t, e.config(), config)
	if kept, err := e.reconcile(t, false); err != nil || kept {
		t.Fatalf("disabled: our trusted handler is removed: %v %v", kept, err)
	}
	stop := path(readJSON(t, e.hooks()), "hooks", "Stop").([]any)
	if len(stop) != 3 {
		t.Fatal("a middle group is emptied, not deleted, so later indices stay put")
	}
	if path(stop, 0, "hooks", 0, "command") != "user-first" || len(path(stop, 1, "hooks").([]any)) != 0 || path(stop, 2, "hooks", 0, "command") != "user-last" {
		t.Fatal(stop)
	}
	cfg := mustRead(t, e.config())
	if strings.Contains(cfg, ourKey) {
		t.Fatal("our trust entry is removed")
	}
	if !strings.Contains(cfg, "sha256:user-last") {
		t.Fatal("the later group's trust key is not moved or removed")
	}
	if !strings.HasPrefix(cfg, "[projects.\"/x\"]\ntrust_level = \"trusted\"\n") {
		t.Fatalf("the user's own table survives: %q", cfg)
	}
}

func TestRemovingOurLastGroupDeletesIt(t *testing.T) {
	e := newCodex(t)
	initial, _ := serdejson.MarshalSortedString(map[string]any{"hooks": map[string]any{"Stop": []any{
		map[string]any{"hooks": []any{map[string]any{"type": "command", "command": "user-only", "timeout": 5}}},
		map[string]any{"hooks": []any{map[string]any{"type": "command", "command": e.command, "timeout": 5}}},
	}}})
	mustWrite(t, e.hooks(), initial)
	if _, err := e.reconcile(t, false); err != nil {
		t.Fatal(err)
	}
	stop := path(readJSON(t, e.hooks()), "hooks", "Stop").([]any)
	if len(stop) != 1 || path(stop, 0, "hooks", 0, "command") != "user-only" {
		t.Fatal(stop)
	}
}

func TestAnUntrustedLeftoverOfOursIsRemovedWhenNotApproved(t *testing.T) {
	e := newCodex(t)
	mustWrite(t, e.hooks(), oursAndUserGroups(t, e.command))
	if kept, err := e.reconcile(t, true); err != nil || kept {
		t.Fatal(kept, err)
	}
	after := mustRead(t, e.hooks())
	if strings.Contains(after, e.command) {
		t.Fatal("the incident's untrusted handler is gone")
	}
	if !strings.Contains(after, "user-first") || !strings.Contains(after, "user-last") {
		t.Fatal(after)
	}
}

func TestATrustedHandlerIsKeptWhenEnabled(t *testing.T) {
	e := newCodex(t)
	if err := e.c.InstallAndTrustLocal(e.ctx, e.home, codexhook.PolicyNone); err != nil {
		t.Fatal(err)
	}
	before := mustRead(t, e.hooks())
	if kept, err := e.reconcile(t, true); err != nil || !kept {
		t.Fatal(kept, err)
	}
	if mustRead(t, e.hooks()) != before {
		t.Fatal("hooks.json changed")
	}
}

func TestANonCanonicalGroupWithOurCommandIsNeverTouched(t *testing.T) {
	e := newCodex(t)
	edited, _ := serdejson.MarshalSortedString(map[string]any{"hooks": map[string]any{"Stop": []any{map[string]any{"matcher": "x", "hooks": []any{map[string]any{"type": "command", "command": e.command, "timeout": 5}}}}}})
	mustWrite(t, e.hooks(), edited)
	if _, err := e.reconcile(t, false); err == nil {
		t.Fatal("someone else changed our group: report, do not edit")
	}
	if mustRead(t, e.hooks()) != edited {
		t.Fatal("hooks.json changed")
	}
}

func TestInstallAndTrustGuardWritesTheExactHashAndKeepsUserBytes(t *testing.T) {
	e := newCodex(t)
	config := "# user\n[projects.\"/x\"]\ntrust_level = \"trusted\"\n"
	mustWrite(t, e.config(), config)
	if st, _ := e.c.GuardStatus(e.ctx, e.home, codexhook.PolicyNone); st.Trust != codexhook.StopNotInstalled {
		t.Fatal(st)
	}
	if err := e.c.InstallAndTrustGuard(e.ctx, e.home, codexhook.PolicyBlock); err != nil {
		t.Fatal(err)
	}
	if st, _ := e.c.GuardStatus(e.ctx, e.home, codexhook.PolicyNone); st.Trust != codexhook.StopTrusted {
		t.Fatal(st)
	}
	after := mustRead(t, e.config())
	if !strings.HasPrefix(after, config) || !strings.Contains(after, codexhook.GuardTrustHash(codexhook.GuardLocalCommand(e.c.DataDir), codexhook.PolicyBlock)) {
		t.Fatal(after)
	}
	if err := e.c.InstallAndTrustGuard(e.ctx, e.home, codexhook.PolicyBlock); err != nil {
		t.Fatal(err)
	}
	groups := path(readJSON(t, e.hooks()), "hooks", "PreToolUse").([]any)
	if path(groups, 0, "hooks", 0, "onFailure") != "block" || len(groups) != 1 {
		t.Fatal("a second trust does not add a second group")
	}
}

func TestObserveLocalRecordsTheGuardStatusForHealth(t *testing.T) {
	RecordGuard("hz-test-host", "/a", "trusted")
	RecordGuard("hz-test-host", "/b", "untrusted")
	v := GuardHealth()
	if v["status"] != "not_effective" {
		t.Fatal(v)
	}
	var row map[string]any
	for _, r := range v["not_effective"].([]any) {
		m := r.(map[string]any)
		if m["host"] == "hz-test-host" {
			if m["codex_home"] == "/a" {
				t.Fatal("trusted account listed")
			}
			row = m
		}
	}
	if row == nil || row["codex_home"] != "/b" || row["message"] != codexhook.GuardNotEffective {
		t.Fatal(row)
	}
	e := newCodex(t)
	e.c.ObserveLocal(e.ctx, e.home)
	if GuardSeen()[[2]string{"local", e.home}] != "not_installed" {
		t.Fatal(GuardSeen())
	}
}

func TestLocalDispatcherWriteErrorShapes(t *testing.T) {
	sentinel := errors.New("disk full sentinel")
	setup := func() Codex {
		fs := portstest.NewFakeLocalFS(&portstest.CallLog{})
		fs.Fail("write_file_atomic", filepath.Join("/data", CodexHookSH), sentinel)
		return Codex{FS: fs, DataDir: "/data"}
	}
	ctx := context.Background()
	if err := setup().InstallAndTrustLocal(ctx, "/codex-home", codexhook.PolicyNone); !errors.Is(err, sentinel) || err.Error() != sentinel.Error() {
		t.Fatalf("InstallAndTrustLocal error = %v, want raw %v", err, sentinel)
	}
	_, err := setup().InstallLocal(ctx, "/codex-home")
	if !errors.Is(err, sentinel) || err.Error() != "writing local codex dispatcher: "+sentinel.Error() {
		t.Fatalf("InstallLocal error = %v, want wrapped text keeping the chain", err)
	}
}
