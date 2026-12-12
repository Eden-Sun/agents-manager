package identitysync

import (
	"encoding/json"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/hosts"
)

func runIdentityHelper(t *testing.T, home, shell, input string) map[string]any {
	t.Helper()
	return runIdentityHelperWithPath(t, home, shell, "/usr/bin:/bin", input)
}

func runIdentityHelperWithPath(t *testing.T, home, shell, path, input string) map[string]any {
	t.Helper()
	cmd := exec.Command("/bin/sh", "-c", "python3 -I -c "+hosts.SHQuote(helper))
	cmd.Env = []string{"HOME=" + home, "SHELL=" + shell, "PATH=" + path}
	cmd.Stdin = strings.NewReader(input)
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("helper 跑失敗：%v：%s", err, out)
	}
	var doc map[string]any
	if err := json.Unmarshal(out, &doc); err != nil {
		t.Fatalf("helper 輸出不是 JSON：%v：%s", err, out)
	}
	return doc
}

func newFakeHome(t *testing.T) string {
	t.Helper()
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	home := filepath.Join(base, "home")
	if err := os.MkdirAll(home, 0o755); err != nil {
		t.Fatal(err)
	}
	return home
}

func firstResult(t *testing.T, doc map[string]any) map[string]any {
	t.Helper()
	rows, ok := doc["results"].([]any)
	if !ok || len(rows) == 0 {
		t.Fatalf("results 缺或空：%v", doc)
	}
	row, ok := rows[0].(map[string]any)
	if !ok {
		t.Fatalf("results[0] 不是物件：%v", rows[0])
	}
	return row
}

func TestTheHelperCreatesAnAliasAndItsDirectoryOnceInAFakeHome(t *testing.T) {
	home := newFakeHome(t)
	input := `{"items":[{"name":"cc2","alias_line":"alias cc2='CLAUDE_CONFIG_DIR=$HOME/.claude-cc2 claude'","dirs":["$HOME/.claude-cc2"]}]}`

	first := runIdentityHelper(t, home, "/bin/bash", input)
	if e, has := first["error"]; has {
		t.Fatalf("首次建立回錯誤：%v", e)
	}
	if first["backup_path"] != nil {
		t.Fatalf("rc 原本不存在，不該有備份：%v", first["backup_path"])
	}
	if row := firstResult(t, first); row["status"] != "created" {
		t.Fatalf("status = %v, want created", row["status"])
	}
	if fi, err := os.Stat(filepath.Join(home, ".claude-cc2")); err != nil || !fi.IsDir() {
		t.Fatalf("目錄沒建出來：%v", err)
	}
	rc, err := os.ReadFile(filepath.Join(home, ".bashrc"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(rc), "alias cc2='CLAUDE_CONFIG_DIR=$HOME/.claude-cc2 claude'") {
		t.Fatalf(".bashrc 缺 alias：%s", rc)
	}

	again := runIdentityHelper(t, home, "/bin/bash", input)
	row := firstResult(t, again)
	if row["status"] != "skipped" || row["reason"] != "already_exists" {
		t.Fatalf("第二次應跳過 already_exists，got %v", row)
	}
	rc, err = os.ReadFile(filepath.Join(home, ".bashrc"))
	if err != nil {
		t.Fatal(err)
	}
	if n := strings.Count(string(rc), "alias cc2="); n != 1 {
		t.Fatalf("alias 出現 %d 次，want 1：%s", n, rc)
	}
}

func TestTheHelperBacksUpAnExistingRcBeforeAppendingAndWritesNoCredentials(t *testing.T) {
	home := newFakeHome(t)
	if err := os.WriteFile(filepath.Join(home, ".bashrc"), []byte("export FOO=1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	credDir := filepath.Join(home, ".claude-cc1")
	if err := os.MkdirAll(credDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(credDir, ".credentials.json"), []byte("secret"), 0o600); err != nil {
		t.Fatal(err)
	}
	input := `{"items":[{"name":"cc3","alias_line":"alias cc3='claude'","dirs":[]}]}`

	doc := runIdentityHelper(t, home, "/bin/bash", input)
	backup, ok := doc["backup_path"].(string)
	if !ok {
		t.Fatalf("rc 已存在時要有備份路徑：%v", doc)
	}
	if got, _ := os.ReadFile(backup); string(got) != "export FOO=1\n" {
		t.Fatalf("備份內容不是原 rc：%q", got)
	}
	rc, err := os.ReadFile(filepath.Join(home, ".bashrc"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(string(rc), "export FOO=1\n") || !strings.Contains(string(rc), "alias cc3='claude'") {
		t.Fatalf(".bashrc 應保留原內容並附加 alias：%s", rc)
	}

	var creds []string
	err = filepath.WalkDir(home, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if strings.Contains(d.Name(), "credential") {
			rel, _ := filepath.Rel(home, p)
			creds = append(creds, rel)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{filepath.Join(".claude-cc1", ".credentials.json")}; !reflect.DeepEqual(creds, want) {
		t.Fatalf("憑證檔只能是原本那個：got %v", creds)
	}
	if _, err := os.Stat(filepath.Join(home, ".claude-cc3")); !os.IsNotExist(err) {
		t.Fatalf("cc3 不該建目錄：%v", err)
	}
}

func TestTheHelperRejectsParentDirectoryTraversalBeforeWritingAnything(t *testing.T) {
	base := t.TempDir()
	home := filepath.Join(base, "home")
	if err := os.MkdirAll(home, 0o755); err != nil {
		t.Fatal(err)
	}
	input := `{"items":[{"name":"cc2","alias_line":"alias cc2='claude'","dirs":["$HOME/../escape"]}]}`

	doc := runIdentityHelper(t, home, "/bin/bash", input)
	if doc["error"] != "bad_dir" {
		t.Fatalf("error = %v, want bad_dir", doc["error"])
	}
	if _, err := os.Stat(filepath.Join(base, "escape")); !os.IsNotExist(err) {
		t.Fatalf("越界目錄不能被建出來：%v", err)
	}
	if _, err := os.Stat(filepath.Join(home, ".bashrc")); !os.IsNotExist(err) {
		t.Fatalf("拒絕後不能寫 rc：%v", err)
	}
}

func TestTheProbeReportsOnlyTheSevenNumberedAliasesFromTheRcFile(t *testing.T) {
	home := newFakeHome(t)
	rc := "alias cc1='CLAUDE_CONFIG_DIR=$HOME/.claude-cc1 claude'\n" +
		"alias cc3='CLAUDE_CONFIG_DIR=$HOME/.x;TOKEN=FAKE_SECRET claude'\n" +
		"alias co0='codex'\n" +
		"alias gk2='grok'\n" +
		"alias ag0='agy'\n" +
		"alias cc7='claude'\n" +
		"alias lead='claude'\n" +
		"export PATH=$HOME/bin:$PATH\n"
	if err := os.WriteFile(filepath.Join(home, ".bashrc"), []byte(rc), 0o644); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("/bin/sh", "-c", probe)
	cmd.Env = []string{"HOME=" + home, "SHELL=/bin/bash", "PATH=" + os.Getenv("PATH")}
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("probe 跑失敗：%v", err)
	}
	var aliases []string
	for _, line := range strings.Split(string(out), "\n") {
		if strings.HasPrefix(line, "AM_ALIAS ") {
			aliases = append(aliases, strings.TrimPrefix(line, "AM_ALIAS "))
		}
	}
	want := []string{
		"alias cc1='CLAUDE_CONFIG_DIR=$HOME/.claude-cc1 claude'",
		"alias co0='codex'",
		"alias gk2='grok'",
	}
	if !reflect.DeepEqual(aliases, want) {
		t.Fatalf("probe 回報的 alias = %q, want %q", aliases, want)
	}
	if !strings.Contains(string(out), "AM_SYNC home "+home) {
		t.Fatalf("probe 沒回報家目錄：%s", out)
	}
	if strings.Contains(string(out), "FAKE_SECRET") || !strings.Contains(string(out), "AM_ALIAS_BLOCKED cc3\n") {
		t.Fatal("probe did not report the refused alias privately")
	}
}
