package trust

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/BurntSushi/toml"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/localfs"
)

func l28Env(pairs ...string) map[string]string {
	out := map[string]string{}
	for i := 0; i+1 < len(pairs); i += 2 {
		out[pairs[i]] = pairs[i+1]
	}
	return out
}

func l28JSON(t *testing.T, s string) map[string]any {
	t.Helper()
	var v map[string]any
	if err := json.Unmarshal([]byte(s), &v); err != nil {
		t.Fatalf("not JSON: %v\n%s", err, s)
	}
	return v
}

func l28TOML(t *testing.T, s string) map[string]any {
	t.Helper()
	var v map[string]any
	if _, err := toml.Decode(s, &v); err != nil {
		t.Fatalf("not TOML: %v\n%s", err, s)
	}
	return v
}

func l28Write(t *testing.T, path, text string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
}

func l28Read(t *testing.T, path string) string {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

func l28Service(home string) *Service {
	return &Service{d: Deps{
		Files:       localfs.New(),
		IdentityEnv: func(context.Context, string, string) map[string]string { return nil },
		LocalHome:   func() string { return home },
		Now:         time.Now,
	}}
}

func TestL28ClaudeStoreFollowsTheIdentityConfigDir(t *testing.T) {
	if got, ok := StorePath("claude", l28Env(), "/home/u"); !ok || got != "/home/u/.claude.json" {
		t.Fatalf("default: %q %v", got, ok)
	}
	if got, _ := StorePath("claude", l28Env("CLAUDE_CONFIG_DIR", "$HOME/.claude-ccompany"), "/home/u"); got != "/home/u/.claude-ccompany/.claude.json" {
		t.Fatalf("CLAUDE_CONFIG_DIR: %q", got)
	}
	if got, _ := StorePath("claude", l28Env("CLAUDE_CONFIG_DIR", "   "), "/home/u"); got != "/home/u/.claude.json" {
		t.Fatalf("blank CLAUDE_CONFIG_DIR must fall back: %q", got)
	}
}

func TestL28CodexStoreFollowsCodexHomeAndOtherKindsHaveNoGate(t *testing.T) {
	if got, ok := StorePath("codex", l28Env(), "/home/u"); !ok || got != "/home/u/.codex/config.toml" {
		t.Fatalf("default: %q %v", got, ok)
	}
	if got, _ := StorePath("codex", l28Env("CODEX_HOME", "~/alt"), "/home/u"); got != "/home/u/alt/config.toml" {
		t.Fatalf("CODEX_HOME: %q", got)
	}
	if got, ok := StorePath("shell", l28Env(), "/home/u"); ok || got != "" {
		t.Fatalf("shell must have no store: %q %v", got, ok)
	}
}

func TestL28AgyStoreIsTheSettingsJSONUnderHomeAndIgnoresOtherEnv(t *testing.T) {
	want := "/home/u/.gemini/antigravity-cli/settings.json"
	if got, ok := StorePath("agy", l28Env(), "/home/u"); !ok || got != want {
		t.Fatalf("default: %q %v", got, ok)
	}
	if got, _ := StorePath("agy", l28Env("GROK_HOME", "/x", "XDG_CONFIG_HOME", "/y"), "/home/u"); got != want {
		t.Fatalf("other env must not move the agy store: %q", got)
	}
}

func TestL28AnAgyIdentityTrustsInsideItsOwnHome(t *testing.T) {
	got, _ := StorePath("agy", l28Env("HOME", "$HOME/.agy-b"), "/home/u")
	if got != "/home/u/.agy-b/.gemini/antigravity-cli/settings.json" {
		t.Fatalf("identity HOME: %q", got)
	}
}

func TestL28GrokStoreFollowsGrokHome(t *testing.T) {
	if got, _ := StorePath("grok", l28Env(), "/h"); got != "/h/.grok/trusted_folders.toml" {
		t.Fatalf("default: %q", got)
	}
	if got, _ := StorePath("grok", l28Env("GROK_HOME", "/x/g2"), "/h"); got != "/x/g2/trusted_folders.toml" {
		t.Fatalf("GROK_HOME: %q", got)
	}
}

func TestL28ClaudeMergeKeepsEveryOtherField(t *testing.T) {
	before := `{
  "numStartups": 447,
  "oauthAccount": {"accountUuid": "abc", "emailAddress": "u@example.com"},
  "tipsHistory": {"new-user-warmup": 8},
  "projects": {
    "/home/u": {"hasTrustDialogAccepted": true, "lastCost": 1.25, "mcpServers": {}},
    "/home/u/other": {"allowedTools": ["Bash"]}
  },
  "autoUpdates": false
}`
	after, changed, err := ClaudeMerge(before, []string{"/data/proj/main"})
	if err != nil || !changed {
		t.Fatalf("changed=%v err=%v", changed, err)
	}
	a, b := l28JSON(t, after), l28JSON(t, before)
	for k, v := range b {
		if k == "projects" {
			continue
		}
		if !reflect.DeepEqual(a[k], v) {
			t.Fatalf("top-level %q lost or changed: %v", k, a[k])
		}
	}
	ap := a["projects"].(map[string]any)
	for k, v := range b["projects"].(map[string]any) {
		if !reflect.DeepEqual(ap[k], v) {
			t.Fatalf("project %q lost or changed: %v", k, ap[k])
		}
	}
	if len(ap) != 3 {
		t.Fatalf("want 3 projects, got %d", len(ap))
	}
	for _, k := range []string{"hasTrustDialogAccepted", "hasClaudeMdExternalIncludesApproved", "hasClaudeMdExternalIncludesWarningShown"} {
		if ap["/data/proj/main"].(map[string]any)[k] != true {
			t.Fatalf("new project lacks %s", k)
		}
	}
	if !strings.HasSuffix(after, "}\n") {
		t.Fatalf("output must end with a closing brace and newline: %q", after[len(after)-3:])
	}
}

func TestL28ClaudeMergeAddsProjectsAndLeavesATrustedPathAlone(t *testing.T) {
	out, changed, err := ClaudeMerge(`{"numStartups": 1}`, []string{"/w"})
	if err != nil || !changed {
		t.Fatal(changed, err)
	}
	v := l28JSON(t, out)
	if v["numStartups"] != float64(1) || v["projects"].(map[string]any)["/w"].(map[string]any)["hasTrustDialogAccepted"] != true {
		t.Fatalf("%s", out)
	}
	out, changed, err = ClaudeMerge("", []string{"/w"})
	if err != nil || !changed {
		t.Fatal(changed, err)
	}
	if l28JSON(t, out)["projects"].(map[string]any)["/w"].(map[string]any)["hasTrustDialogAccepted"] != true {
		t.Fatalf("empty file: %s", out)
	}
	if _, changed, err := ClaudeMerge(out, []string{"/w"}); err != nil || changed {
		t.Fatalf("already trusted must not rewrite: changed=%v err=%v", changed, err)
	}
	out, _, err = ClaudeMerge(`{"projects":{"/w":{"lastCost":3}}}`, []string{"/w"})
	if err != nil {
		t.Fatal(err)
	}
	entry := l28JSON(t, out)["projects"].(map[string]any)["/w"].(map[string]any)
	if entry["lastCost"] != float64(3) || entry["hasTrustDialogAccepted"] != true {
		t.Fatalf("existing project entry: %v", entry)
	}
}

func TestL28ClaudeMergeRefusesAFileItDoesNotUnderstand(t *testing.T) {
	for _, s := range []string{"not json", "[1,2]", `{"projects": 7}`, `{"projects": {"/w": 7}}`} {
		if _, _, err := ClaudeMerge(s, []string{"/w"}); err == nil {
			t.Fatalf("accepted %q", s)
		}
	}
}

func TestL28CodexMergeKeepsCommentsAndOtherTables(t *testing.T) {
	before := "# my codex config\nmodel = \"gpt-5\"\n\n[tui]\ntheme = \"dark\"\n\n[projects.\"/home/u/project\"]\ntrust_level = \"trusted\"\n"
	out, changed, err := CodexMerge(before, []string{"/data/proj/dev-1"})
	if err != nil || !changed {
		t.Fatal(changed, err)
	}
	if !strings.HasPrefix(out, "# my codex config\n") {
		t.Fatalf("comment lost:\n%s", out)
	}
	if !strings.Contains(out, "[tui]\ntheme = \"dark\"") {
		t.Fatalf("table lost:\n%s", out)
	}
	if !strings.Contains(out, "[projects.\"/home/u/project\"]") {
		t.Fatalf("existing project lost:\n%s", out)
	}
	if !strings.Contains(out, "[projects.\"/data/proj/dev-1\"]") {
		t.Fatalf("new project missing:\n%s", out)
	}
	v := l28TOML(t, out)
	projects := v["projects"].(map[string]any)
	if v["model"] != "gpt-5" || projects["/home/u/project"].(map[string]any)["trust_level"] != "trusted" || projects["/data/proj/dev-1"].(map[string]any)["trust_level"] != "trusted" {
		t.Fatalf("%v", v)
	}
	if _, changed, err := CodexMerge(out, []string{"/data/proj/dev-1"}); err != nil || changed {
		t.Fatalf("already trusted must not rewrite: changed=%v err=%v", changed, err)
	}
	fresh, _, err := CodexMerge("", []string{"/w"})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(fresh, "[projects.\"/w\"]") || strings.Contains(fresh, "\n[projects]\n") {
		t.Fatalf("fresh file:\n%s", fresh)
	}
	if _, _, err := CodexMerge("nope = ", []string{"/w"}); err == nil {
		t.Fatal("a broken TOML file must be refused")
	}
}

func TestL28GrokMergeWritesWhatGrokWritesAndLeavesATrustedFolderAlone(t *testing.T) {
	existing := "[folders.\"/Users/me/project/agents-manager\"]\ntrusted = true\ndecided_at = 1789389148\n"
	out, changed, err := GrokMerge(existing, []string{"/tmp/rt"}, 42)
	if err != nil || !changed {
		t.Fatal(changed, err)
	}
	folders := l28TOML(t, out)["folders"].(map[string]any)
	rt := folders["/tmp/rt"].(map[string]any)
	if rt["trusted"] != true || rt["decided_at"] != int64(42) {
		t.Fatalf("new folder: %v", rt)
	}
	if folders["/Users/me/project/agents-manager"].(map[string]any)["decided_at"] != int64(1789389148) {
		t.Fatalf("existing folder changed: %v", folders)
	}
	if strings.Contains(out, "[folders]\n") {
		t.Fatalf("bare [folders] header:\n%s", out)
	}
	if _, changed, err := GrokMerge(out, []string{"/tmp/rt"}, 99); err != nil || changed {
		t.Fatalf("already trusted must not rewrite: changed=%v err=%v", changed, err)
	}
	if _, _, err := GrokMerge("folders = 3", []string{"/tmp/rt"}, 1); err == nil {
		t.Fatal("folders that is not a table must be refused")
	}
}

func TestL28AgyMergeMergesIntoTheUsersSettingsAndIsIdempotent(t *testing.T) {
	home := t.TempDir()
	store := filepath.Join(home, ".gemini", "antigravity-cli", "settings.json")
	l28Write(t, store, `{"colorScheme":"light","statusLine":{"type":"command","command":"/x"}}`)
	svc := l28Service(home)
	bot := db.Bot{Kind: "agy", EnvJSON: "{}"}
	if msgs := svc.local(context.Background(), bot, "/w/a"); len(msgs) != 0 {
		t.Fatal(msgs)
	}
	before := l28Read(t, store)
	stamp := time.Unix(1000000000, 0)
	if err := os.Chtimes(store, stamp, stamp); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(store)
	if err != nil {
		t.Fatal(err)
	}
	if msgs := svc.local(context.Background(), bot, "/w/a"); len(msgs) != 0 {
		t.Fatal(msgs)
	}
	after, err := os.Stat(store)
	if err != nil {
		t.Fatal(err)
	}
	if l28Read(t, store) != before || !after.ModTime().Equal(info.ModTime()) {
		t.Fatal("already trusted file was rewritten")
	}
	v := l28JSON(t, before)
	if !reflect.DeepEqual(v["trustedWorkspaces"], []any{"/w/a"}) || v["colorScheme"] != "light" {
		t.Fatalf("%v", v)
	}
	if v["statusLine"].(map[string]any)["command"] != "/x" {
		t.Fatalf("statusLine changed: %v", v["statusLine"])
	}
	l28Write(t, store, "{ nope")
	if msgs := svc.local(context.Background(), bot, "/w/b"); len(msgs) == 0 {
		t.Fatal("invalid settings accepted")
	}
	if got := l28Read(t, store); got != "{ nope" {
		t.Fatalf("refused file was rewritten: %q", got)
	}
}

func TestL28CanonicalResolvesSymlinksAndSurvivesAMissingDirectory(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "real"), 0o755); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, "link")
	if err := os.Symlink(filepath.Join(dir, "real"), link); err != nil {
		t.Fatal(err)
	}
	want, err := filepath.EvalSymlinks(filepath.Join(dir, "real"))
	if err != nil {
		t.Fatal(err)
	}
	if got := Canonical(context.Background(), localfs.New(), link); got != want {
		t.Fatalf("symlink not resolved: %q want %q", got, want)
	}
	if got := Canonical(context.Background(), localfs.New(), "/no/such/dir/anywhere"); got != "/no/such/dir/anywhere" {
		t.Fatalf("missing directory: %q", got)
	}
}

func TestL28ConcurrentPretrustsOfOneStoreLoseNothing(t *testing.T) {
	home := t.TempDir()
	store := filepath.Join(home, ".claude.json")
	l28Write(t, store, `{"numStartups": 9}`)
	svc := l28Service(home)
	bot := db.Bot{Kind: "claude", EnvJSON: "{}"}
	const n = 12
	for round := range 20 {
		var wg sync.WaitGroup
		errs := make(chan error, n)
		for i := range n {
			wg.Add(1)
			go func() {
				defer wg.Done()
				path := fmt.Sprintf("/w/%d/%d", round, i)
				msgs := svc.local(context.Background(), bot, path)
				if len(msgs) != 0 {
					errs <- fmt.Errorf("%v", msgs)
				} else {
					errs <- nil
				}
			}()
		}
		wg.Wait()
		close(errs)
		for err := range errs {
			if err != nil {
				t.Fatalf("round %d: a concurrent pre-trust must not fail: %v", round, err)
			}
		}
		projects := l28JSON(t, l28Read(t, store))["projects"].(map[string]any)
		for i := range n {
			entry, ok := projects[fmt.Sprintf("/w/%d/%d", round, i)].(map[string]any)
			if !ok || entry["hasTrustDialogAccepted"] != true {
				t.Fatalf("round %d: /w/%d/%d was lost", round, round, i)
			}
		}
	}
}

func TestL28MarkTrustedIsAtomicAndIdempotentOnDisk(t *testing.T) {
	home := t.TempDir()
	store := filepath.Join(home, ".claude.json")
	l28Write(t, store, `{"numStartups": 9, "projects": {"/keep": {"lastCost": 2}}}`)
	svc := l28Service(home)
	bot := db.Bot{Kind: "claude", EnvJSON: "{}"}
	for _, path := range []string{"/w1", "/w2"} {
		if msgs := svc.local(context.Background(), bot, path); len(msgs) != 0 {
			t.Fatal(msgs)
		}
	}
	v := l28JSON(t, l28Read(t, store))
	projects := v["projects"].(map[string]any)
	if v["numStartups"] != float64(9) || projects["/keep"].(map[string]any)["lastCost"] != float64(2) {
		t.Fatalf("existing fields lost: %v", v)
	}
	if projects["/w1"].(map[string]any)["hasTrustDialogAccepted"] != true || projects["/w2"].(map[string]any)["hasTrustDialogAccepted"] != true {
		t.Fatalf("new projects missing: %v", projects)
	}
	before := l28Read(t, store)
	stamp := time.Unix(1000000000, 0)
	if err := os.Chtimes(store, stamp, stamp); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(store)
	if err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"/w1", "/w2"} {
		if msgs := svc.local(context.Background(), bot, path); len(msgs) != 0 {
			t.Fatal(msgs)
		}
	}
	after, err := os.Stat(store)
	if err != nil {
		t.Fatal(err)
	}
	if l28Read(t, store) != before || !after.ModTime().Equal(info.ModTime()) {
		t.Fatal("a no-op pre-trust rewrote the file")
	}
	entries, err := os.ReadDir(home)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 {
		t.Fatalf("temp files left behind: %v", entries)
	}

	if msgs := svc.local(context.Background(), db.Bot{Kind: "shell", EnvJSON: "{}"}, "/w1"); len(msgs) != 0 {
		t.Fatalf("a kind without a store must do nothing: %v", msgs)
	}
	if _, err := os.Stat(filepath.Join(home, "shell-nothing")); err == nil {
		t.Fatal("a kind without a store created a file")
	}
	if msgs := svc.local(context.Background(), db.Bot{Kind: "codex", EnvJSON: "{}"}, "/w1"); len(msgs) != 0 {
		t.Fatalf("codex: %v", msgs)
	}
	cx := filepath.Join(home, ".codex", "config.toml")
	if got := l28TOML(t, l28Read(t, cx))["projects"].(map[string]any)["/w1"].(map[string]any)["trust_level"]; got != "trusted" {
		t.Fatalf("codex trust: %v", got)
	}
	first := l28Read(t, cx)
	if err := os.Chtimes(cx, stamp, stamp); err != nil {
		t.Fatal(err)
	}
	cxInfo, err := os.Stat(cx)
	if err != nil {
		t.Fatal(err)
	}
	msgs := svc.local(context.Background(), db.Bot{Kind: "codex", EnvJSON: "{}"}, "/w1")
	cxAfter, err := os.Stat(cx)
	if err != nil {
		t.Fatal(err)
	}
	if len(msgs) != 0 || l28Read(t, cx) != first || !cxInfo.ModTime().Equal(cxAfter.ModTime()) {
		t.Fatalf("second pre-trust must leave the file alone: %v", msgs)
	}
}

func TestL28MarkTrustedKeepsTheOriginalFileMode(t *testing.T) {
	home := t.TempDir()
	store := filepath.Join(home, ".claude.json")
	l28Write(t, store, "{}")
	if err := os.Chmod(store, 0o640); err != nil {
		t.Fatal(err)
	}
	if msgs := l28Service(home).local(context.Background(), db.Bot{Kind: "claude", EnvJSON: "{}"}, "/w"); len(msgs) != 0 {
		t.Fatal(msgs)
	}
	fi, err := os.Stat(store)
	if err != nil {
		t.Fatal(err)
	}
	if fi.Mode().Perm() != 0o640 {
		t.Fatalf("mode changed to %o", fi.Mode().Perm())
	}
	if l28JSON(t, l28Read(t, store))["projects"].(map[string]any)["/w"].(map[string]any)["hasTrustDialogAccepted"] != true {
		t.Fatal("workspace not trusted")
	}
}

func TestL28MarkTrustedResolvesSymlinksAndKeepsTheSymlink(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "dotfiles", ".claude.json")
	l28Write(t, target, `{"numStartups": 1}`)
	store := filepath.Join(dir, ".claude.json")
	if err := os.Symlink(target, store); err != nil {
		t.Fatal(err)
	}
	if msgs := l28Service(dir).local(context.Background(), db.Bot{Kind: "claude", EnvJSON: "{}"}, "/workspace"); len(msgs) != 0 {
		t.Fatal(msgs)
	}
	fi, err := os.Lstat(store)
	if err != nil {
		t.Fatal(err)
	}
	if fi.Mode()&os.ModeSymlink == 0 {
		t.Fatal("symlink was overwritten with a regular file")
	}
	v := l28JSON(t, l28Read(t, target))
	if v["projects"].(map[string]any)["/workspace"].(map[string]any)["hasTrustDialogAccepted"] != true {
		t.Fatalf("symlink target not trusted: %v", v)
	}
}

func TestL28GrokLocalWritesTrustedFolder(t *testing.T) {
	home := t.TempDir()
	path := "/workspace"
	if msgs := l28Service(home).local(context.Background(), db.Bot{Kind: "grok", EnvJSON: "{}"}, path); len(msgs) != 0 {
		t.Fatal(msgs)
	}
	store := filepath.Join(home, ".grok", "trusted_folders.toml")
	folders := l28TOML(t, l28Read(t, store))["folders"].(map[string]any)
	if folders[path].(map[string]any)["trusted"] != true {
		t.Fatalf("folder not trusted: %v", folders)
	}
}

func TestL28ANewIdentityTrustDirectoryIsCreated0700(t *testing.T) {
	dir := t.TempDir()
	store := filepath.Join(dir, ".codex", "config.toml")
	if changed, err := UpdateFile(context.Background(), localfs.New(), store, func(existing string) (string, bool, error) {
		return CodexMerge(existing, []string{"/workspace"})
	}); err != nil || !changed {
		t.Fatal(changed, err)
	}
	fi, err := os.Stat(filepath.Join(dir, ".codex"))
	if err != nil {
		t.Fatal(err)
	}
	if fi.Mode().Perm() != 0o700 {
		t.Fatalf("new identity directory got %o, want 700", fi.Mode().Perm())
	}
}

func TestL28RemoteTrustWriteSetsPrivateUmaskBeforeCreatingDirectories(t *testing.T) {
	script := remoteWriteScript("'/home/bot/.codex/config.toml'", "'missing'", "body")
	private := strings.Index(script, "umask 077")
	if private < 0 {
		t.Fatalf("remote write must set a private umask:\n%s", script)
	}
	mkdir := strings.Index(script, "mkdir -p")
	if mkdir < 0 {
		t.Fatalf("remote write must create its parent:\n%s", script)
	}
	if private > mkdir {
		t.Fatalf("remote mkdir runs before the private umask:\n%s", script)
	}
}
