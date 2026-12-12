//go:build unix

package clihooks

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/setup"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/localfs"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/serdejson"
)

func commands(t *testing.T, text, event string) []string {
	t.Helper()
	v, err := serdejson.DecodeAny(text)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	groups, _ := v.(map[string]any)["hooks"].(map[string]any)[event].([]any)
	for _, g := range groups {
		hooks, _ := g.(map[string]any)["hooks"].([]any)
		for _, h := range hooks {
			if c, ok := commandOf(h); ok {
				out = append(out, c)
			}
		}
	}
	return out
}

func userHook(cmd string) map[string]any {
	return map[string]any{"hooks": []any{map[string]any{"type": "command", "command": cmd, "timeout": 9}}}
}

func js(t *testing.T, v any) *string {
	t.Helper()
	s, err := serdejson.MarshalSortedString(v)
	if err != nil {
		t.Fatal(err)
	}
	return &s
}

func eqList(t *testing.T, got []string, want ...string) {
	t.Helper()
	if !slices.Equal(got, want) {
		t.Fatalf("got %q want %q", got, want)
	}
}

func ptr(s string) *string { return &s }

func TestTheMergeReplacesOnlyOurEntryAndKeepsEverythingTheUserAdded(t *testing.T) {
	existing := js(t, map[string]any{
		"hooks": map[string]any{
			"SessionStart": []any{
				map[string]any{"hooks": []any{map[string]any{"type": "command", "command": "/data/grok-hook.sh", "timeout": 5}}},
				userHook("/home/u/my-start.sh"),
			},
			"Stop":       []any{map[string]any{"hooks": []any{map[string]any{"type": "command", "command": "/data/grok-hook.sh", "timeout": 5}}}},
			"PreToolUse": []any{userHook("/home/u/guard.sh")},
		},
		"note": "user key outside hooks",
	})
	merged := GrokHooksMerged(existing, "/data/grok-hook.sh")
	eqList(t, commands(t, merged, "SessionStart"), "/data/grok-hook.sh", "/home/u/my-start.sh")
	eqList(t, commands(t, merged, "Stop"), "/data/grok-hook.sh")
	eqList(t, commands(t, merged, "PreToolUse"), "/home/u/guard.sh")
	if decodeObject(&merged)["note"] != "user key outside hooks" {
		t.Fatal("hooks 以外的鍵也留著")
	}
	if again := GrokHooksMerged(&merged, "/data/grok-hook.sh"); !sameValue(decodeObject(&again), decodeObject(&merged)) {
		t.Fatal("not idempotent")
	}
	mixed := js(t, map[string]any{"hooks": map[string]any{"Stop": []any{map[string]any{"hooks": []any{
		map[string]any{"type": "command", "command": "/old/dir/grok-hook.sh", "timeout": 5},
		map[string]any{"type": "command", "command": "/home/u/after-stop.sh"},
	}}}}})
	eqList(t, commands(t, GrokHooksMerged(mixed, "/data/grok-hook.sh"), "Stop"), "/old/dir/grok-hook.sh", "/home/u/after-stop.sh", "/data/grok-hook.sh")

	malformed := js(t, map[string]any{"hooks": map[string]any{"Stop": []any{map[string]any{"hooks": []any{map[string]any{"type": "prompt", "command": "/data/grok-hook.sh", "timeout": 99}}}}}})
	repaired := GrokHooksMerged(malformed, "/data/grok-hook.sh")
	got := decodeObject(&repaired)["hooks"].(map[string]any)["Stop"].([]any)[0].(map[string]any)["hooks"].([]any)[0]
	if !sameValue(got, map[string]any{"type": "command", "command": "/data/grok-hook.sh", "timeout": 5}) {
		t.Fatal(got)
	}
}

func TestAMissingOrUnreadableFileGetsAFreshOne(t *testing.T) {
	for _, existing := range []*string{nil, ptr(""), ptr("not json"), ptr("[1,2]"), ptr(`{"hooks": "nope"}`)} {
		v := GrokHooksMerged(existing, "/data/grok-hook.sh")
		eqList(t, commands(t, v, "SessionStart"), "/data/grok-hook.sh")
		eqList(t, commands(t, v, "Stop"), "/data/grok-hook.sh")
	}
}

func TestAUsersHookNamedGrokHookShIsNotRemovedAsOurs(t *testing.T) {
	existing := js(t, map[string]any{"hooks": map[string]any{"Stop": []any{userHook("/home/u/scripts/grok-hook.sh")}}})
	eqList(t, commands(t, GrokHooksMerged(existing, "/data/grok-hook.sh"), "Stop"), "/home/u/scripts/grok-hook.sh", "/data/grok-hook.sh")
}

func TestGrokHomeFailsClosedWithoutHomeAndPreservesAnExplicitRootOverride(t *testing.T) {
	if _, ok := SelectedGrokHome(map[string]string{}, ""); ok {
		t.Fatal("no HOME must not become `/.grok`")
	}
	if got, _ := SelectedGrokHome(map[string]string{"GROK_HOME": "/"}, ""); got != "/" {
		t.Fatal(got)
	}
	if got, _ := SelectedGrokHome(map[string]string{"GROK_HOME": "/tmp/grok///"}, ""); got != "/tmp/grok" {
		t.Fatal(got)
	}
}

type grokEnv struct {
	ctx      context.Context
	g        Grok
	grokHome string
	path     string
	env      map[string]string
}

func newGrok(t *testing.T) grokEnv {
	t.Helper()
	g := Grok{FS: localfs.New(), DataDir: t.TempDir(), Exe: "/opt/agm/agents-managerd"}
	home := t.TempDir()
	return grokEnv{ctx: context.Background(), g: g, grokHome: home, path: g.HooksPath(home), env: map[string]string{"GROK_HOME": home}}
}

func modeOf(t *testing.T, p string) os.FileMode {
	t.Helper()
	st, err := os.Stat(p)
	if err != nil {
		t.Fatal(err)
	}
	return st.Mode().Perm()
}

func TestStartingAGrokBotKeepsUnknownSameNamedHooksAndAddsItsOwn(t *testing.T) {
	e := newGrok(t)
	dispatcher := filepath.Join(e.g.DataDir, "grok-hook.sh")
	stale := *js(t, map[string]any{"hooks": map[string]any{
		"SessionStart": []any{map[string]any{"hooks": []any{map[string]any{"type": "prompt", "command": dispatcher, "timeout": 99}}}, userHook("/home/u/mine.sh")},
		"Stop":         []any{map[string]any{"hooks": []any{map[string]any{"type": "command", "command": dispatcher, "timeout": 5}}}},
	}})
	mustWrite(t, e.path, stale)
	if err := os.Chmod(e.path, 0o640); err != nil {
		t.Fatal(err)
	}
	if _, err := e.g.InstallLocal(e.ctx, e.env, ""); err != nil {
		t.Fatal(err)
	}
	text := mustRead(t, e.path)
	eqList(t, commands(t, text, "SessionStart"), dispatcher, "/home/u/mine.sh")
	eqList(t, commands(t, text, "Stop"), dispatcher)
	if !sameValue(path(decodeObject(&text), "hooks", "SessionStart", 0, "hooks", 0, "timeout"), 5) {
		t.Fatal("本 dispatcher 的壞 entry 要修回")
	}
	if !exists(dispatcher) {
		t.Fatal("dispatcher 本身也在")
	}
	if modeOf(t, e.path) != 0o640 {
		t.Fatal("權限照原檔")
	}
	if entries, _ := os.ReadDir(filepath.Dir(e.path)); len(entries) != 1 {
		t.Fatalf("原子寫入不留暫存檔：%v", entries)
	}
	if err := os.Chmod(e.path, 0o666); err != nil {
		t.Fatal(err)
	}
	mustWrite(t, e.path, stale)
	if _, err := e.g.InstallLocal(e.ctx, e.env, ""); err != nil {
		t.Fatal(err)
	}
	if modeOf(t, e.path) != 0o600 {
		t.Fatal(modeOf(t, e.path))
	}
}

func TestLocalGrokInstallDoesNotReadThroughAHookFileSymlink(t *testing.T) {
	e := newGrok(t)
	if err := os.MkdirAll(filepath.Dir(e.path), 0o755); err != nil {
		t.Fatal(err)
	}
	victim := filepath.Join(e.grokHome, "private-settings.json")
	mustWrite(t, victim, `{"note":"private target contents","hooks":{"Stop":[]}}`)
	if err := os.Symlink(victim, e.path); err != nil {
		t.Fatal(err)
	}
	if _, err := e.g.InstallLocal(e.ctx, e.env, ""); err == nil {
		t.Fatal("expected error")
	}
	if fi, _ := os.Lstat(e.path); fi.Mode()&os.ModeSymlink == 0 {
		t.Fatal("the untrusted hook path stays untouched")
	}
	if mustRead(t, victim) != `{"note":"private target contents","hooks":{"Stop":[]}}` {
		t.Fatal("victim changed")
	}
}

func TestStartupRepairsPermissionsEvenWhenBothGrokHookFilesHaveCorrectContents(t *testing.T) {
	e := newGrok(t)
	if _, err := e.g.InstallLocal(e.ctx, e.env, ""); err != nil {
		t.Fatal(err)
	}
	dispatcher := filepath.Join(e.g.DataDir, "grok-hook.sh")
	if err := os.Chmod(dispatcher, 0o777); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(e.path, 0o666); err != nil {
		t.Fatal(err)
	}
	if changed, err := e.g.InstallLocal(e.ctx, e.env, ""); err != nil || !changed {
		t.Fatalf("permission-only repairs count as changes: %v %v", changed, err)
	}
	if modeOf(t, dispatcher) != 0o700 {
		t.Fatal("dispatcher stays private and executable")
	}
	if modeOf(t, e.path) != 0o600 {
		t.Fatal("hook config is not writable by other users")
	}
}

func TestAStaleHookIsReplacedOnlyWhenItsScriptProvesAgentsManagerOwnership(t *testing.T) {
	e := newGrok(t)
	oldDispatcher := filepath.Join(t.TempDir(), "grok-hook.sh")
	mustWrite(t, oldDispatcher, setup.LocalGrokDispatchSH("/old/agents-managerd", "/old/data", ""))
	userSameName := "/home/u/scripts/grok-hook.sh"
	mustWrite(t, e.path, *js(t, map[string]any{"hooks": map[string]any{"Stop": []any{map[string]any{"hooks": []any{
		map[string]any{"type": "command", "command": oldDispatcher, "timeout": 5},
		map[string]any{"type": "command", "command": userSameName, "timeout": 9},
	}}}}}))
	if _, err := e.g.InstallLocal(e.ctx, e.env, ""); err != nil {
		t.Fatal(err)
	}
	eqList(t, commands(t, mustRead(t, e.path), "Stop"), filepath.Join(e.g.DataDir, "grok-hook.sh"), userSameName)
}

func TestAUserDispatcherCannotClaimOwnershipWithTheGenericHeaderPrefix(t *testing.T) {
	e := newGrok(t)
	userDispatcher := filepath.Join(t.TempDir(), "grok-hook.sh")
	mustWrite(t, userDispatcher, "#!/bin/sh\n# agents-manager grok dispatcher for an unrelated user hook\nprintf 'user hook\\n'\n")
	mustWrite(t, e.path, *js(t, map[string]any{"hooks": map[string]any{"Stop": []any{map[string]any{"hooks": []any{
		map[string]any{"type": "command", "command": userDispatcher, "timeout": 5},
	}}}}}))
	if _, err := e.g.InstallLocal(e.ctx, e.env, ""); err != nil {
		t.Fatal(err)
	}
	got := commands(t, mustRead(t, e.path), "Stop")
	if !slices.Contains(got, userDispatcher) {
		t.Fatalf("a user-owned same-name hook stays installed: %q", got)
	}
	if !slices.Contains(got, filepath.Join(e.g.DataDir, "grok-hook.sh")) {
		t.Fatalf("the current daemon dispatcher is still installed: %q", got)
	}
	if mustRead(t, userDispatcher) != "#!/bin/sh\n# agents-manager grok dispatcher for an unrelated user hook\nprintf 'user hook\\n'\n" {
		t.Fatal("the unrelated script stays untouched")
	}
}

func TestDaemonStartRepairsAWrongHookFileButNeverCreatesOrTouchesAGoodOne(t *testing.T) {
	e := newGrok(t)
	if changed, err := e.g.HealAtStartup(e.ctx, e.grokHome, ""); err != nil || changed {
		t.Fatalf("沒有檔：什麼都不做：%v %v", changed, err)
	}
	if exists(e.path) {
		t.Fatal("沒有 grok 的機器不建檔")
	}
	mustWrite(t, e.path, `{"hooks":{"Stop":[{"hooks":[{"type":"command","command":"/home/u/scripts/grok-hook.sh"}]}]}}`)
	if changed, err := e.g.HealAtStartup(e.ctx, e.grokHome, ""); err != nil || !changed {
		t.Fatalf("補上本 daemon 的 dispatcher：%v %v", changed, err)
	}
	dispatcher := filepath.Join(e.g.DataDir, "grok-hook.sh")
	text := mustRead(t, e.path)
	eqList(t, commands(t, text, "Stop"), "/home/u/scripts/grok-hook.sh", dispatcher)
	eqList(t, commands(t, text, "SessionStart"), dispatcher)

	before, _ := os.Stat(e.path)
	time.Sleep(20 * time.Millisecond)
	if changed, err := e.g.HealAtStartup(e.ctx, e.grokHome, ""); err != nil || changed {
		t.Fatalf("本來就對：不碰：%v %v", changed, err)
	}
	if after, _ := os.Stat(e.path); !after.ModTime().Equal(before.ModTime()) {
		t.Fatal("mtime changed")
	}
	if err := os.Remove(dispatcher); err != nil {
		t.Fatal(err)
	}
	if changed, err := e.g.HealAtStartup(e.ctx, e.grokHome, ""); err != nil || !changed {
		t.Fatal(changed, err)
	}
	if !exists(dispatcher) {
		t.Fatal("dispatcher not rewritten")
	}
}

func TestWithoutGrokHomeTheHookFileLandsUnderTheGivenHome(t *testing.T) {
	e := newGrok(t)
	home := t.TempDir()
	if _, err := e.g.InstallLocal(e.ctx, map[string]string{}, home); err != nil {
		t.Fatal(err)
	}
	if !exists(filepath.Join(home, ".grok", "hooks", setup.GrokHooksFileFor(""))) {
		t.Fatal("寫進了給定的家目錄")
	}
	e.g.FS = boundFS{FS: localfs.New(), root: e.g.DataDir}
	other := t.TempDir()
	if _, err := e.g.InstallLocal(e.ctx, map[string]string{}, other); err == nil {
		t.Fatal("家目錄在受限範圍外，寫入要被 port 擋下")
	}
	if exists(filepath.Join(other, ".grok")) {
		t.Fatal("受限範圍外一個檔都不能建")
	}
}

func TestLocalGrokHooksGetAPreToolUseKillGuardAndRemoteOnesDoNot(t *testing.T) {
	local := GrokHooksMergedLocal(nil, "/data/grok-hook.sh")
	eqList(t, commands(t, local, "PreToolUse"), "/data/grok-hook.sh")
	eqList(t, commands(t, local, "Stop"), "/data/grok-hook.sh")
	remote := GrokHooksMerged(nil, "/data/grok-hook.sh")
	if _, ok := decodeObject(&remote)["hooks"].(map[string]any)["PreToolUse"]; ok {
		t.Fatal("remote must not subscribe PreToolUse")
	}
	existing := js(t, map[string]any{"hooks": map[string]any{"PreToolUse": []any{userHook("/home/u/guard.sh")}}})
	m := GrokHooksMergedLocal(existing, "/data/grok-hook.sh")
	eqList(t, commands(t, m, "PreToolUse"), "/home/u/guard.sh", "/data/grok-hook.sh")
	eqList(t, commands(t, GrokHooksMergedLocal(&m, "/data/grok-hook.sh"), "PreToolUse"), "/home/u/guard.sh", "/data/grok-hook.sh")
}

func TestRemoteGrokHooksPointPreToolUseAtTheShKillGuard(t *testing.T) {
	guard := "'/h/.config/agents-manager/kill-guard.sh' grok"
	existing := js(t, map[string]any{"hooks": map[string]any{"PreToolUse": []any{userHook("/home/u/guard.sh")}}})
	v := GrokHooksMergedRemote(existing, "/h/.config/agents-manager/grok-hook.sh", guard)
	eqList(t, commands(t, v, "PreToolUse"), "/home/u/guard.sh", guard)
	eqList(t, commands(t, v, "Stop"), "/h/.config/agents-manager/grok-hook.sh")
	eqList(t, commands(t, v, "SessionStart"), "/h/.config/agents-manager/grok-hook.sh")
	if again := GrokHooksMergedRemote(&v, "/h/.config/agents-manager/grok-hook.sh", guard); !sameValue(decodeObject(&again), decodeObject(&v)) {
		t.Fatal("冪等")
	}
}
