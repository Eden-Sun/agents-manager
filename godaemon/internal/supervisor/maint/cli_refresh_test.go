package maint

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/localfs"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisor/store"
)

func withBin(t *testing.T, content string) string {
	t.Helper()
	d := t.TempDir()
	if err := os.MkdirAll(filepath.Join(d, "bin"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(d, "bin", "agm"), []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	for f, body := range map[string]string{"CLAUDE.md": "claude", "persona.md": "persona", "runtime.json": `{"model":"x"}`} {
		if err := os.WriteFile(filepath.Join(d, f), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return d
}

func binMode(t *testing.T, path string) os.FileMode {
	t.Helper()
	st, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	return st.Mode().Perm()
}

func readFile(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func baks(t *testing.T, d string) []string {
	t.Helper()
	entries, err := os.ReadDir(filepath.Join(d, "bin"))
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), "agm.bak-") {
			out = append(out, e.Name())
		}
	}
	return out
}

func TestAReaderOnlyEverSeesAWhole0755Executable(t *testing.T) {
	fsys := localfs.New()
	ctx := context.Background()
	dir := t.TempDir()
	bin := filepath.Join(dir, "agm")
	oldBody := strings.Repeat("# old\n", 20000)
	newBody := strings.Repeat("# new\n", 20000)
	if err := InstallExecutable(ctx, fsys, bin, []byte(oldBody)); err != nil {
		t.Fatal(err)
	}

	var stop atomic.Bool
	var reads int64
	var mu sync.Mutex
	var torn []string
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		for !stop.Load() {
			if st, err := os.Stat(bin); err == nil && st.Mode().Perm() != 0o755 {
				mu.Lock()
				torn = append(torn, "權限 "+st.Mode().Perm().String())
				mu.Unlock()
			}
			if b, err := os.ReadFile(bin); err == nil {
				atomic.AddInt64(&reads, 1)
				got := string(b)
				if got != "" && got != oldBody && got != newBody {
					mu.Lock()
					torn = append(torn, "半截內容")
					mu.Unlock()
				}
			}
		}
	}()
	for i := 0; i < 60; i++ {
		body := oldBody
		if i%2 == 0 {
			body = newBody
		}
		if i%10 == 0 {
			_ = os.Remove(bin)
		}
		if err := InstallExecutable(ctx, fsys, bin, []byte(body)); err != nil {
			t.Fatal(err)
		}
	}
	stop.Store(true)
	wg.Wait()
	mu.Lock()
	defer mu.Unlock()
	if len(torn) != 0 {
		t.Fatalf("讀到半截的內容、或權限不是 0755 的瞬間：%v", torn)
	}
	if atomic.LoadInt64(&reads) == 0 {
		t.Fatal("讀者一次都沒讀到，這條沒有真的驗到東西")
	}
}

func TestTheExecutableIs0755TheMomentItAppears(t *testing.T) {
	fsys := localfs.New()
	ctx := context.Background()
	dir := t.TempDir()
	bin := filepath.Join(dir, "agm")
	if err := InstallExecutable(ctx, fsys, bin, []byte("#!/usr/bin/env python3\n")); err != nil {
		t.Fatal(err)
	}
	if got := binMode(t, bin); got != 0o755 {
		t.Fatalf("建出來就該是 0755，實際 %o", got)
	}
	if err := os.Chmod(bin, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := InstallExecutable(ctx, fsys, bin, []byte("#!/usr/bin/env python3\nprint(1)\n")); err != nil {
		t.Fatal(err)
	}
	if got := binMode(t, bin); got != 0o755 {
		t.Fatalf("覆寫之後也要是 0755，實際 %o", got)
	}
	entries, _ := os.ReadDir(dir)
	for _, e := range entries {
		if strings.Contains(e.Name(), ".am-tmp.") {
			t.Fatalf("暫存檔沒清掉：%s", e.Name())
		}
	}
}

func TestSameContentIsNotRewritten(t *testing.T) {
	d := withBin(t, "NEW")
	bin := filepath.Join(d, "bin", "agm")
	if err := os.Chmod(bin, 0o755); err != nil {
		t.Fatal(err)
	}
	st, _ := os.Stat(bin)
	before := st.ModTime()
	out, err := RefreshCLI(context.Background(), localfs.New(), d, "NEW")
	if err != nil || out.Outcome != CLIUnchanged {
		t.Fatalf("out=%+v err=%v", out, err)
	}
	st, _ = os.Stat(bin)
	if !st.ModTime().Equal(before) {
		t.Fatal("內容一樣卻被重寫")
	}
	if len(baks(t, d)) != 0 {
		t.Fatal("不該備份")
	}
}

func TestSameContentNonExecutableCLIIsReportedStaleAndRepaired(t *testing.T) {
	s := shadowStore(t, "")
	ctx := context.Background()
	fsys := localfs.New()
	d := withBin(t, "NEW")
	bin := filepath.Join(d, "bin", "agm")
	if err := os.Chmod(bin, 0o644); err != nil {
		t.Fatal(err)
	}
	seedBot(t, s, "patrol-bot")
	if _, err := store.GetOrInit(ctx, s); err != nil {
		t.Fatal(err)
	}
	if err := store.SetEnv(ctx, s, "patrol-bot", "p", d); err != nil {
		t.Fatal(err)
	}

	dirs := ConfiguredRoleDirs(ctx, s, DefaultDirs{})
	before := Status(ctx, fsys, dirs, "NEW")
	if before.Roles[0].State != "stale" {
		t.Fatalf("same bytes without execute permission are unusable: %+v", before)
	}
	result := RefreshWith(ctx, s, fsys, dirs, "NEW")
	if result[0].Outcome != "refreshed" {
		t.Fatalf("%+v", result)
	}
	if got := binMode(t, bin); got != 0o755 {
		t.Fatalf("mode=%o", got)
	}
	if got := Status(ctx, fsys, dirs, "NEW").Roles[0].State; got != "ok" {
		t.Fatalf("state=%s", got)
	}
}

func TestDifferentContentIsBackedUpAndReplacedExecutableAndNothingElseMoves(t *testing.T) {
	d := withBin(t, "OLD")
	out, err := RefreshCLI(context.Background(), localfs.New(), d, "NEW")
	if err != nil {
		t.Fatal(err)
	}
	name := "agm.bak-" + ShortHash([]byte("OLD"))
	if out.Outcome != CLIRefreshed || out.OldHash == nil || *out.OldHash != ShortHash([]byte("OLD")) || out.NewHash != ShortHash([]byte("NEW")) || out.Backup == nil || *out.Backup != name {
		t.Fatalf("out=%+v", out)
	}
	if got := readFile(t, filepath.Join(d, "bin", "agm")); got != "NEW" {
		t.Fatalf("agm=%q", got)
	}
	if got := readFile(t, filepath.Join(d, "bin", name)); got != "OLD" {
		t.Fatalf("backup=%q", got)
	}
	if got := binMode(t, filepath.Join(d, "bin", "agm")); got != 0o755 {
		t.Fatalf("mode=%o", got)
	}
	for f, want := range map[string]string{"CLAUDE.md": "claude", "persona.md": "persona", "runtime.json": `{"model":"x"}`} {
		if got := readFile(t, filepath.Join(d, f)); got != want {
			t.Fatalf("%s moved: %q", f, got)
		}
	}
}

func TestTheSameOldVersionIsBackedUpOnce(t *testing.T) {
	d := withBin(t, "OLD")
	fsys := localfs.New()
	ctx := context.Background()
	if _, err := RefreshCLI(ctx, fsys, d, "NEW"); err != nil {
		t.Fatal(err)
	}
	bak := filepath.Join(d, "bin", "agm.bak-"+ShortHash([]byte("OLD")))
	st, _ := os.Stat(bak)
	stamp := st.ModTime()
	if err := os.WriteFile(filepath.Join(d, "bin", "agm"), []byte("OLD"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := RefreshCLI(ctx, fsys, d, "NEWER"); err != nil {
		t.Fatal(err)
	}
	if got := baks(t, d); len(got) != 1 || got[0] != "agm.bak-"+ShortHash([]byte("OLD")) {
		t.Fatalf("baks=%v", got)
	}
	st, _ = os.Stat(bak)
	if !st.ModTime().Equal(stamp) {
		t.Fatal("備份被重寫")
	}
	if got := readFile(t, filepath.Join(d, "bin", "agm")); got != "NEWER" {
		t.Fatalf("agm=%q", got)
	}
}

func TestAMissingDirectoryIsSkippedNotCreated(t *testing.T) {
	ctx := context.Background()
	fsys := localfs.New()
	d := filepath.Join(t.TempDir(), "never-set-up")
	out, err := RefreshCLI(ctx, fsys, d, "NEW")
	if err != nil || out.Outcome != CLISkipped {
		t.Fatalf("out=%+v err=%v", out, err)
	}
	if _, err := os.Stat(d); !os.IsNotExist(err) {
		t.Fatalf("目錄不該被代建: %v", err)
	}
	bare := t.TempDir()
	out, err = RefreshCLI(ctx, fsys, bare, "NEW")
	if err != nil || out.Outcome != CLISkipped {
		t.Fatalf("out=%+v err=%v", out, err)
	}
	if _, err := os.Stat(filepath.Join(bare, "bin")); !os.IsNotExist(err) {
		t.Fatalf("bin 不該被代建: %v", err)
	}
}

func TestTheHashIsStableAcrossBuilds(t *testing.T) {
	if got := ShortHash(nil); got != "cbf29ce48422" {
		t.Fatalf("empty=%s", got)
	}
	if got := ShortHash([]byte("a")); got != "af63dc4c8601" {
		t.Fatalf("a=%s", got)
	}
}

func TestTheStatusReportsAStaleCLIAndRefreshReplacesItWithoutARestart(t *testing.T) {
	s := shadowStore(t, "")
	ctx := context.Background()
	fsys := localfs.New()
	patrol := withBin(t, "OLD")
	seedBot(t, s, "patrol-bot")
	if _, err := store.GetOrInit(ctx, s); err != nil {
		t.Fatal(err)
	}
	if err := store.SetEnv(ctx, s, "patrol-bot", "p", patrol); err != nil {
		t.Fatal(err)
	}
	dirs := ConfiguredRoleDirs(ctx, s, DefaultDirs{})

	st := Status(ctx, fsys, dirs, "NEW")
	if st.EmbeddedHash != ShortHash([]byte("NEW")) || st.Roles[0].Role != "patrol" || st.Roles[0].State != "stale" {
		t.Fatalf("%+v", st)
	}
	if st.Roles[0].InstalledHash == nil || *st.Roles[0].InstalledHash != ShortHash([]byte("OLD")) {
		t.Fatalf("installed=%v", st.Roles[0].InstalledHash)
	}

	RefreshWith(ctx, s, fsys, dirs, "NEW")
	st = Status(ctx, fsys, dirs, "NEW")
	if st.Roles[0].State != "ok" {
		t.Fatalf("%+v", st)
	}
	if got := readFile(t, filepath.Join(patrol, "bin", "agm")); got != "NEW" {
		t.Fatalf("agm=%q", got)
	}
	if got := readFile(t, filepath.Join(patrol, "persona.md")); got != "persona" {
		t.Fatalf("只動 bin/agm: persona=%q", got)
	}

	bare := t.TempDir()
	dirs = append(dirs, RoleDir{Role: store.RoleResponder, Dir: bare})
	st = Status(ctx, fsys, dirs, "NEW")
	if st.Roles[1].Role != "responder" || st.Roles[1].State != "not_set_up" {
		t.Fatalf("%+v", st)
	}
	if _, err := os.Stat(filepath.Join(bare, "bin")); !os.IsNotExist(err) {
		t.Fatalf("bin 不該被代建")
	}
}

func TestStartupRefreshesConfiguredRolesOnlyAndAWriteFailureDoesNotStopBoot(t *testing.T) {
	s := shadowStore(t, "")
	ctx := context.Background()
	fsys := localfs.New()
	patrol := withBin(t, "OLD")
	responder := withBin(t, "OLD")
	seedBot(t, s, "patrol-bot")
	if _, err := store.GetOrInit(ctx, s); err != nil {
		t.Fatal(err)
	}
	if err := store.SetEnv(ctx, s, "patrol-bot", "p", patrol); err != nil {
		t.Fatal(err)
	}
	RefreshWith(ctx, s, fsys, ConfiguredRoleDirs(ctx, s, DefaultDirs{}), "NEW")
	if got := readFile(t, filepath.Join(patrol, "bin", "agm")); got != "NEW" {
		t.Fatalf("patrol=%q", got)
	}
	if got := readFile(t, filepath.Join(responder, "bin", "agm")); got != "OLD" {
		t.Fatalf("未設定的角色不該被動: %q", got)
	}

	seedBot(t, s, "responder-bot")
	if err := store.SetRoleEnv(ctx, s, store.RoleResponder, "responder-bot", "p", responder); err != nil {
		t.Fatal(err)
	}
	before, err := store.GetRole(ctx, s, store.RoleResponder)
	if err != nil {
		t.Fatal(err)
	}
	if os.Geteuid() == 0 {
		t.Skip("root ignores directory permissions, so the write-failure half cannot run")
	}
	bin := filepath.Join(responder, "bin")
	if err := os.Chmod(bin, 0o555); err != nil {
		t.Fatal(err)
	}
	RefreshWith(ctx, s, fsys, ConfiguredRoleDirs(ctx, s, DefaultDirs{}), "NEW")
	if err := os.Chmod(bin, 0o755); err != nil {
		t.Fatal(err)
	}
	if got := readFile(t, filepath.Join(bin, "agm")); got != "OLD" {
		t.Fatalf("寫不進去時舊檔要留著: %q", got)
	}
	if got := readFile(t, filepath.Join(responder, "persona.md")); got != "persona" {
		t.Fatalf("persona=%q", got)
	}
	if got := scalarString(t, s, "SELECT COUNT(*) || '|' || payload_json FROM supervisor_inbox WHERE kind='agm_cli_stale'"); !strings.HasPrefix(got, "1|") || !strings.Contains(got, `"role":"responder"`) {
		t.Fatalf("inbox=%s", got)
	}
	after, err := store.GetRole(ctx, s, store.RoleResponder)
	if err != nil {
		t.Fatal(err)
	}
	if after.Identity != before.Identity || after.Model != before.Model || after.Effort != before.Effort {
		t.Fatal("刷新 CLI 不該動身份／model／effort")
	}
}

func TestRefreshReportsEachRolesOutcomeAndTheFailureReason(t *testing.T) {
	s := shadowStore(t, "")
	ctx := context.Background()
	fsys := localfs.New()
	patrol := withBin(t, "OLD")
	responder := withBin(t, "OLD")
	if err := os.Remove(filepath.Join(responder, "bin", "agm")); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(responder, "bin", "agm"), 0o755); err != nil {
		t.Fatal(err)
	}
	seedBot(t, s, "patrol-bot")
	if _, err := store.GetOrInit(ctx, s); err != nil {
		t.Fatal(err)
	}
	if err := store.SetEnv(ctx, s, "patrol-bot", "p", patrol); err != nil {
		t.Fatal(err)
	}
	seedBot(t, s, "responder-bot")
	if err := store.SetRoleEnv(ctx, s, store.RoleResponder, "responder-bot", "p", responder); err != nil {
		t.Fatal(err)
	}

	r := RefreshWith(ctx, s, fsys, ConfiguredRoleDirs(ctx, s, DefaultDirs{}), "NEW")
	if r[0].Role != "patrol" || r[0].Outcome != "refreshed" || r[0].Error != "" {
		t.Fatalf("%+v", r)
	}
	if r[1].Role != "responder" || r[1].Outcome != "failed" || r[1].Error == "" {
		t.Fatalf("%+v", r)
	}

	r = RefreshWith(ctx, s, fsys, ConfiguredRoleDirs(ctx, s, DefaultDirs{}), "NEW")
	if r[0].Outcome != "unchanged" || r[1].Outcome != "failed" {
		t.Fatalf("%+v", r)
	}
}
