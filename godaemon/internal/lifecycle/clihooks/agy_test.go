//go:build unix

package clihooks

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/agy"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/localfs"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/serdejson"
)

type agyEnv struct {
	ctx  context.Context
	a    Agy
	home string
}

func newAgy(t *testing.T) agyEnv {
	t.Helper()
	data := t.TempDir()
	return agyEnv{ctx: context.Background(), a: Agy{FS: localfs.New(), DataDir: data, Exe: "/opt/agm/agents-managerd"}, home: t.TempDir()}
}

func mustWrite(t *testing.T, p, s string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(s), 0o644); err != nil {
		t.Fatal(err)
	}
}

func mustRead(t *testing.T, p string) string {
	t.Helper()
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func readJSON(t *testing.T, p string) map[string]any {
	t.Helper()
	v, err := serdejson.DecodeAny(mustRead(t, p))
	if err != nil {
		t.Fatal(err)
	}
	return v.(map[string]any)
}

func path(v any, keys ...any) any {
	for _, k := range keys {
		switch k := k.(type) {
		case string:
			v = v.(map[string]any)[k]
		case int:
			v = v.([]any)[k]
		}
	}
	return v
}

func asJSON(v any) string {
	s, _ := serdejson.MarshalSortedString(v)
	return s
}

func TestInstallMergesOnlyOurEntriesIntoTheUsersFilesAtomically(t *testing.T) {
	e := newAgy(t)
	hooks, settings := agy.HooksPath(e.home), agy.SettingsPath(e.home)
	mustWrite(t, hooks, `{"their-tool":{"enabled":true,"Stop":[{"type":"command","command":"/x/stop.sh"}]}}`)
	mustWrite(t, settings, `{"colorScheme":"dark","trustedWorkspaces":["/already"],"permissions":{"allow":["command(git)"]}}`)

	if changed, err := e.a.InstallAt(e.ctx, e.home); err != nil || !changed {
		t.Fatalf("first install writes: %v %v", changed, err)
	}
	h := readJSON(t, hooks)
	if path(h, "their-tool", "Stop", 0, "command") != "/x/stop.sh" {
		t.Fatal("別的工具的 hook 原封不動")
	}
	dispatcher := filepath.Join(e.a.DataDir, agy.DispatchSH)
	for _, event := range agy.HookEvents {
		cmd := path(h, "agents-manager", event, 0, "command").(string)
		if !strings.Contains(cmd, dispatcher) || !strings.HasSuffix(cmd, event) {
			t.Fatal(cmd)
		}
	}
	s := readJSON(t, settings)
	if s["colorScheme"] != "dark" || asJSON(s["trustedWorkspaces"]) != `["/already"]` || asJSON(path(s, "permissions", "allow")) != `["command(git)"]` {
		t.Fatalf("信任清單不是 install 的事：%v", s)
	}
	if _, ok := s["statusLine"]; ok {
		t.Fatal("the status line rides on the per-run --settings, not the user's settings.json", s["statusLine"])
	}
	entries, _ := os.ReadDir(filepath.Dir(hooks))
	var names []string
	for _, d := range entries {
		names = append(names, d.Name())
	}
	if !slices.Equal(names, []string{"hooks.json"}) {
		t.Fatalf("原子寫入不留暫存檔：%v", names)
	}
	if changed, err := e.a.InstallAt(e.ctx, e.home); err != nil || changed {
		t.Fatalf("第二次什麼都不用改：%v %v", changed, err)
	}
}

func TestInstallLeavesAUsersOwnStatusLineAndUnreadableFilesAlone(t *testing.T) {
	e := newAgy(t)
	settings := agy.SettingsPath(e.home)
	mine := `{"statusLine":{"type":"command","command":"/home/me/bar.sh"}}`
	mustWrite(t, settings, mine)
	if _, err := e.a.InstallAt(e.ctx, e.home); err != nil {
		t.Fatal(err)
	}
	if mustRead(t, settings) != mine {
		t.Fatal("使用者自己的 statusLine 不碰（連排版都不動）")
	}

	broken := t.TempDir()
	hooks := agy.HooksPath(broken)
	mustWrite(t, hooks, "{ not json")
	if _, err := e.a.InstallAt(e.ctx, broken); err == nil {
		t.Fatal("讀不懂就回錯")
	}
	if mustRead(t, hooks) != "{ not json" {
		t.Fatal("而且不覆寫")
	}
}

type boundFS struct {
	*localfs.FS
	root string
}

var errOutside = errors.New("outside the shadow root")

func (f boundFS) guard(p string) error {
	if strings.HasPrefix(filepath.Clean(p), f.root+string(filepath.Separator)) {
		return nil
	}
	return errOutside
}

func (f boundFS) MkdirAll(ctx context.Context, p string, perm fs.FileMode) error {
	if err := f.guard(p); err != nil {
		return err
	}
	return f.FS.MkdirAll(ctx, p, perm)
}

func (f boundFS) WriteFileAtomic(ctx context.Context, p string, data []byte, mode fs.FileMode) error {
	if err := f.guard(p); err != nil {
		return err
	}
	return f.FS.WriteFileAtomic(ctx, p, data, mode)
}

func (f boundFS) WriteFileAtomicChecked(ctx context.Context, p string, data []byte, mode fs.FileMode, beforeRename func() error) error {
	if err := f.guard(p); err != nil {
		return err
	}
	return f.FS.WriteFileAtomicChecked(ctx, p, data, mode, beforeRename)
}

var _ ports.LocalFS = boundFS{}

func TestInstallLocalWritesOnlyThroughTheLocalFSPort(t *testing.T) {
	e := newAgy(t)
	e.a.FS = boundFS{FS: localfs.New(), root: e.a.DataDir}
	if _, err := e.a.InstallAt(e.ctx, e.home); !errors.Is(err, errOutside) {
		t.Fatalf("家目錄在受限範圍外，寫入要被 port 擋下：%v", err)
	}
	if _, err := os.Stat(agy.HooksPath(e.home)); !os.IsNotExist(err) {
		t.Fatal("家目錄一個檔都不能建")
	}
	if _, err := os.Stat(agy.SettingsPath(e.home)); !os.IsNotExist(err) {
		t.Fatal("家目錄一個檔都不能建")
	}
}

func writeExec(t *testing.T, p, body string) {
	t.Helper()
	if err := os.WriteFile(p, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
}

func runDispatcher(t *testing.T, script string, args []string, env ...string) (string, int) {
	t.Helper()
	sh := filepath.Join(t.TempDir(), "agy-hook.sh")
	writeExec(t, sh, script)
	cmd := exec.Command(sh, args...)
	cmd.Env = append([]string{"PATH=/usr/bin:/bin"}, env...)
	out, err := cmd.Output()
	code := 0
	if ee, ok := err.(*exec.ExitError); ok {
		code = ee.ExitCode()
	} else if err != nil {
		t.Fatal(err)
	}
	return string(out), code
}

func exists(p string) bool {
	_, err := os.Stat(p)
	return err == nil
}

func TestTheDispatcherAlwaysAnswersEmptyJSONForHooksNothingForTheStatusLineAndExitsZero(t *testing.T) {
	dir := t.TempDir()
	stub, log := filepath.Join(dir, "daemon"), filepath.Join(dir, "calls.log")
	writeExec(t, stub, "#!/bin/sh\necho \"$@\" >> \"$AM_TEST_LOG\"\necho SHOULD-NOT-REACH-AGY-STDOUT\nexit 3\n")
	script := agy.DispatchScript(stub, "/data dir", "")
	env := []string{"AM_BOT_ID=bot1", "AM_HOOK_TOKEN=tok", "AM_PORT=7791", "AM_TEST_LOG=" + log}

	if out, code := runDispatcher(t, script, []string{"Stop"}, env...); out != "{}\n" || code != 0 {
		t.Fatalf("daemon 的 stdout 不能漏給 agy，失敗也照樣 exit 0：%q %d", out, code)
	}
	if out, code := runDispatcher(t, script, []string{"state"}, env...); out != "" || code != 0 {
		t.Fatalf("statusLine 什麼都不印：%q %d", out, code)
	}
	calls := mustRead(t, log)
	if !strings.Contains(calls, "hook agy --bot bot1 --port 7791 --data-dir /data dir --event Stop") || !strings.Contains(calls, "--event state") {
		t.Fatal(calls)
	}
	if err := os.Remove(log); err != nil {
		t.Fatal(err)
	}
	if out, code := runDispatcher(t, script, []string{"PreInvocation"}, "AM_TEST_LOG="+log); out != "{}\n" || code != 0 {
		t.Fatalf("%q %d", out, code)
	}
	if exists(log) {
		t.Fatal("沒有 AM_BOT_ID／AM_HOOK_TOKEN：不呼叫 daemon")
	}
}

func TestAPreToolUseDenialReachesAgyButNothingElseDoes(t *testing.T) {
	deny := `{"hookSpecificOutput":{"permissionDecision":"deny"},"decision":"deny"}`
	dir := t.TempDir()
	stub, log := filepath.Join(dir, "daemon"), filepath.Join(dir, "calls.log")
	writeExec(t, stub, "#!/bin/sh\ncat > /dev/null\necho \"$@\" >> \"$AM_TEST_LOG\"\necho '"+deny+"'\n")
	script := agy.DispatchScript(stub, "/d", "")
	env := []string{"AM_BOT_ID=b", "AM_HOOK_TOKEN=t", "AM_TEST_LOG=" + log}
	if out, code := runDispatcher(t, script, []string{"PreToolUse"}, env...); strings.TrimSpace(out) != deny || code != 0 {
		t.Fatalf("%q %d", out, code)
	}
	if !strings.Contains(mustRead(t, log), "--event PreToolUse") {
		t.Fatal("guard not called")
	}
	if out, code := runDispatcher(t, script, []string{"Stop"}, env...); out != "{}\n" || code != 0 {
		t.Fatalf("%q %d", out, code)
	}
	failing := filepath.Join(dir, "failing")
	writeExec(t, failing, "#!/bin/sh\nexit 7\n")
	out, code := runDispatcher(t, agy.DispatchScript(failing, "/d", ""), []string{"PreToolUse"}, env...)
	v, err := serdejson.DecodeAny(strings.TrimSpace(out))
	if err != nil || path(v, "decision") != "deny" || code != 0 {
		t.Fatalf("守門非 0 結束：fail closed，印 deny 並 exit 0：%q %d", out, code)
	}
	if strings.TrimSpace(out) != agy.UnavailableDecision() {
		t.Fatal(out)
	}
	silent := filepath.Join(dir, "silent")
	writeExec(t, silent, "#!/bin/sh\nexit 0\n")
	if out, code := runDispatcher(t, agy.DispatchScript(silent, "/d", ""), []string{"PreToolUse"}, env...); out != "" || code != 0 {
		t.Fatalf("守門判定放行：空 stdout：%q %d", out, code)
	}
	if err := os.Remove(log); err != nil {
		t.Fatal(err)
	}
	if out, code := runDispatcher(t, script, []string{"PreToolUse"}, "AM_TEST_LOG="+log); out != "" || code != 0 {
		t.Fatalf("沒有 AM_BOT_ID：拋棄式目錄裡的 agy 不能被擋：%q %d", out, code)
	}
	if exists(log) {
		t.Fatal("daemon called")
	}
}

func TestAPreToolUseAllowPrintsNothingOnEveryEarlyExit(t *testing.T) {
	dir := t.TempDir()
	stub, log := filepath.Join(dir, "daemon"), filepath.Join(dir, "calls.log")
	writeExec(t, stub, "#!/bin/sh\ncat > /dev/null\necho \"$@\" >> \"$AM_TEST_LOG\"\nexit 0\n")
	env := []string{"AM_BOT_ID=b", "AM_HOOK_TOKEN=t", "AM_TEST_LOG=" + log}
	if out, code := runDispatcher(t, agy.DispatchScript(stub, "/d", ""), []string{"PreToolUse"}, env...); out != "" || code != 0 {
		t.Fatalf("%q %d", out, code)
	}
	if err := os.Remove(log); err != nil {
		t.Fatal(err)
	}
	if out, code := runDispatcher(t, agy.DispatchScript(stub, "/d", ""), []string{"PreToolUse"}); out != "" || code != 0 {
		t.Fatalf("%q %d", out, code)
	}
	if exists(log) {
		t.Fatal("沒有 bot env：不呼叫 daemon")
	}
	inst := agy.DispatchScript(stub, "/d", "alpha")
	if out, code := runDispatcher(t, inst, []string{"PreToolUse"}, "AM_INSTANCE=beta", "AM_BOT_ID=b", "AM_HOOK_TOKEN=t", "AM_TEST_LOG="+log); out != "" || code != 0 {
		t.Fatalf("%q %d", out, code)
	}
	if exists(log) {
		t.Fatal("AM_INSTANCE 不符：不呼叫 daemon")
	}
	if out, _ := runDispatcher(t, inst, []string{"Stop"}, "AM_INSTANCE=beta", "AM_BOT_ID=b", "AM_HOOK_TOKEN=t"); out != "{}\n" {
		t.Fatalf("%q", out)
	}
}

func TestTheDispatcherOnlyServesItsOwnDaemonInstance(t *testing.T) {
	dir := t.TempDir()
	stub, log := filepath.Join(dir, "daemon"), filepath.Join(dir, "calls.log")
	writeExec(t, stub, "#!/bin/sh\necho x >> \"$AM_TEST_LOG\"\n")
	base := []string{"AM_BOT_ID=b", "AM_HOOK_TOKEN=t", "AM_TEST_LOG=" + log}
	prod, dev := agy.DispatchScript(stub, "/d", ""), agy.DispatchScript(stub, "/d", "dev")
	runDispatcher(t, prod, []string{"Stop"}, append(slices.Clone(base), "AM_INSTANCE=dev")...)
	runDispatcher(t, dev, []string{"Stop"}, base...)
	if exists(log) {
		t.Fatal("別顆 daemon 實例的 pane 不處理")
	}
	runDispatcher(t, prod, []string{"Stop"}, base...)
	runDispatcher(t, dev, []string{"Stop"}, append(slices.Clone(base), "AM_INSTANCE=dev")...)
	if n := len(strings.Split(strings.TrimSpace(mustRead(t, log)), "\n")); n != 2 {
		t.Fatalf("lines = %d", n)
	}
}

func installedFiles(home, data string) []string {
	return []string{filepath.Join(data, agy.DispatchSH), agy.HooksPath(home)}
}

func mtimes(t *testing.T, files []string) []time.Time {
	t.Helper()
	var out []time.Time
	for _, p := range files {
		st, err := os.Stat(p)
		if err != nil {
			t.Fatal(err)
		}
		out = append(out, st.ModTime())
	}
	return out
}

func TestHealRewritesAnOldDispatcherToThisBinarysVersion(t *testing.T) {
	e := newAgy(t)
	if _, err := e.a.InstallAt(e.ctx, e.home); err != nil {
		t.Fatal(err)
	}
	dispatcher := filepath.Join(e.a.DataDir, agy.DispatchSH)
	mustWrite(t, dispatcher, "#!/bin/sh\necho old\n")
	if changed, err := e.a.HealAt(e.ctx, e.home); err != nil || !changed {
		t.Fatalf("舊版 dispatcher 要改寫：%v %v", changed, err)
	}
	if text := mustRead(t, dispatcher); strings.Contains(text, "echo old") || !strings.Contains(text, "agy dispatcher") {
		t.Fatal(text)
	}
	if changed, err := e.a.HealAt(e.ctx, e.home); err != nil || changed {
		t.Fatalf("改完再修就沒事了：%v %v", changed, err)
	}
}

func TestHealOnAnUpToDateInstallChangesNoFileAndKeepsTheUsersEntries(t *testing.T) {
	e := newAgy(t)
	if _, err := e.a.InstallAt(e.ctx, e.home); err != nil {
		t.Fatal(err)
	}
	hooks := agy.HooksPath(e.home)
	root := readJSON(t, hooks)
	root["herdr"] = map[string]any{"enabled": true, "PreInvocation": []any{map[string]any{"type": "command", "command": "bash herdr.sh", "timeout": 10}}}
	text, _ := serdejson.MarshalPrettySortedString(root)
	mustWrite(t, hooks, text+"\n")
	files := installedFiles(e.home, e.a.DataDir)
	before := mtimes(t, files)
	time.Sleep(20 * time.Millisecond)
	if changed, err := e.a.HealAt(e.ctx, e.home); err != nil || changed {
		t.Fatalf("內容已經正確：不改：%v %v", changed, err)
	}
	if !slices.EqualFunc(mtimes(t, files), before, time.Time.Equal) {
		t.Fatal("installed files keep their mtime (no extra write)")
	}
	if asJSON(readJSON(t, hooks)["herdr"]) != asJSON(root["herdr"]) {
		t.Fatal("使用者的 entry 原樣保留")
	}
}

func TestHealWithoutAnyInstallRecordCreatesNothing(t *testing.T) {
	e := newAgy(t)
	if changed, err := e.a.HealAt(e.ctx, e.home); err != nil || changed {
		t.Fatalf("沒裝過：不建任何檔：%v %v", changed, err)
	}
	for _, p := range installedFiles(e.home, e.a.DataDir) {
		if exists(p) {
			t.Fatal(p)
		}
	}
}

func TestHealRefusesABrokenHooksFileInsteadOfOverwritingIt(t *testing.T) {
	e := newAgy(t)
	mustWrite(t, agy.HooksPath(e.home), "{ not json")
	if _, err := e.a.HealAt(e.ctx, e.home); err == nil {
		t.Fatal("壞掉就回錯")
	}
	if mustRead(t, agy.HooksPath(e.home)) != "{ not json" {
		t.Fatal("而且不覆寫")
	}
}

func TestUpdateFileFollowsASymlinkedStoreAndKeepsTheLink(t *testing.T) {
	dir := t.TempDir()
	real := filepath.Join(dir, "dotfiles", "settings.json")
	mustWrite(t, real, `{"a":1}`)
	if err := os.Chmod(real, 0o640); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, "settings.json")
	if err := os.Symlink(real, link); err != nil {
		t.Fatal(err)
	}
	changed, err := UpdateFile(context.Background(), localfs.New(), link, func(string) (string, bool, error) { return "{\"a\":2}\n", true, nil })
	if err != nil || !changed {
		t.Fatal(changed, err)
	}
	if fi, _ := os.Lstat(link); fi.Mode()&os.ModeSymlink == 0 {
		t.Fatal("symlink 被換成一般檔")
	}
	if mustRead(t, real) != "{\"a\":2}\n" {
		t.Fatal(mustRead(t, real))
	}
	if fi, _ := os.Stat(real); fi.Mode().Perm() != 0o640 {
		t.Fatalf("權限沿用原檔：%v", fi.Mode().Perm())
	}
}

func TestAGuardThatHangsIsCutOffAndDenied(t *testing.T) {
	if _, err := exec.LookPath("timeout"); err != nil {
		if _, err := exec.LookPath("gtimeout"); err != nil {
			t.Skip("no timeout or gtimeout")
		}
	}
	guard := filepath.Join(t.TempDir(), "hanging-guard")
	writeExec(t, guard, "#!/bin/sh\nsleep 30\n")
	started := time.Now()
	out, code := runDispatcher(t, agy.DispatchScript(guard, "/no/such/data-dir", ""), []string{"PreToolUse"}, "AM_BOT_ID=b1", "AM_HOOK_TOKEN=t")
	if took := time.Since(started); took >= 20*time.Second {
		t.Fatalf("the guard ran %v past its time limit", took)
	}
	if code != 0 || strings.TrimSpace(out) != agy.UnavailableDecision() {
		t.Fatalf("%q %d", out, code)
	}
}

func TestInstallTakesOurOldStatusLineOutOfTheUsersSettings(t *testing.T) {
	e := newAgy(t)
	settings := agy.SettingsPath(e.home)
	mustWrite(t, settings, `{"colorScheme":"dark","statusLine":{"type":"command","command":"'`+filepath.Join(e.a.DataDir, agy.DispatchSH)+`' state","stack_with_default":true}}`)
	if changed, err := e.a.InstallAt(e.ctx, e.home); err != nil || !changed {
		t.Fatal(changed, err)
	}
	s := readJSON(t, settings)
	if _, ok := s["statusLine"]; ok || s["colorScheme"] != "dark" {
		t.Fatal(s)
	}
}
