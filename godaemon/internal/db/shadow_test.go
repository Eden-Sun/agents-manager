package db

import (
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/schemaguard"
)

func shadowCopyOf(t *testing.T, live string) string {
	t.Helper()
	dst := filepath.Join(t.TempDir(), FileName)
	src, err := sql.Open("sqlite", "file:"+Path(live)+"?mode=ro")
	if err != nil {
		t.Fatal(err)
	}
	defer src.Close()
	if _, err := src.Exec("VACUUM INTO '" + dst + "'"); err != nil {
		t.Fatal(err)
	}
	return dst
}

func openROForTest(t *testing.T, dir string) *sql.DB {
	t.Helper()
	ro, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ro.Close() })
	return ro
}

func openShadowForTest(t *testing.T, shadow, live string) *sql.DB {
	t.Helper()
	sh, err := OpenShadowRW(shadow, live)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { sh.Close() })
	return sh
}

func TestOpenShadowRWRefusesARelativePath(t *testing.T) {
	t.Parallel()
	live := makeDataDir(t, schemaguard.PinnedVersion)
	if _, err := OpenShadowRW(FileName, live); err == nil {
		t.Fatal("a relative shadow path must be refused")
	}
}

func TestOpenShadowRWNeedsAnAbsoluteLiveDataDir(t *testing.T) {
	t.Parallel()
	live := makeDataDir(t, schemaguard.PinnedVersion)
	shadow := shadowCopyOf(t, live)
	for _, dir := range []string{"", "relative/dir"} {
		if _, err := OpenShadowRW(shadow, dir); err == nil || !strings.Contains(err.Error(), "正式資料目錄必須是非空絕對路徑") {
			t.Fatalf("liveDataDir %q must be refused, got %v", dir, err)
		}
	}
}

func TestOpenShadowRWRefusesWhenTheLiveDatabaseCannotBeStatted(t *testing.T) {
	t.Parallel()
	live := makeDataDir(t, schemaguard.PinnedVersion)
	shadow := shadowCopyOf(t, live)
	empty := t.TempDir()
	if _, err := OpenShadowRW(shadow, empty); err == nil || !strings.Contains(err.Error(), "stat 失敗") {
		t.Fatalf("a live dir without a database must be refused, got %v", err)
	}
}

func TestOpenShadowRWRefusesAMissingFileAndCreatesNothing(t *testing.T) {
	t.Parallel()
	live := makeDataDir(t, schemaguard.PinnedVersion)
	missing := filepath.Join(t.TempDir(), FileName)
	if _, err := OpenShadowRW(missing, live); err == nil {
		t.Fatal("expected an error for a missing shadow database")
	}
	if _, err := os.Stat(missing); !os.IsNotExist(err) {
		t.Fatalf("OpenShadowRW must not create the file, stat err = %v", err)
	}
}

func TestOpenShadowRWRefusesTheLiveDatabaseItself(t *testing.T) {
	t.Parallel()
	live := makeDataDir(t, schemaguard.PinnedVersion)
	if _, err := OpenShadowRW(Path(live), live); err == nil {
		t.Fatal("the live database must never be opened as a shadow")
	}
}

func TestOpenShadowRWRefusesAFileInsideTheLiveDir(t *testing.T) {
	t.Parallel()
	live := makeDataDir(t, schemaguard.PinnedVersion)
	sub := filepath.Join(live, "sub")
	if err := os.Mkdir(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	inside := filepath.Join(sub, FileName)
	if err := os.WriteFile(inside, mustRead(t, shadowCopyOf(t, live)), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := OpenShadowRW(inside, live); err == nil || !strings.Contains(err.Error(), "正式資料目錄") {
		t.Fatalf("a shadow inside the live data dir must be refused, got %v", err)
	}
}

func TestOpenShadowRWRefusesASymlinkIntoTheLiveDir(t *testing.T) {
	t.Parallel()
	live := makeDataDir(t, schemaguard.PinnedVersion)
	link := filepath.Join(t.TempDir(), FileName)
	if err := os.Symlink(Path(live), link); err != nil {
		t.Fatal(err)
	}
	if _, err := OpenShadowRW(link, live); err == nil {
		t.Fatal("a symlink that resolves into the live dir must be refused")
	}
}

func TestOpenShadowRWRefusesAHardLinkOfTheLiveDatabase(t *testing.T) {
	t.Parallel()
	live := makeDataDir(t, schemaguard.PinnedVersion)
	link := filepath.Join(t.TempDir(), FileName)
	if err := os.Link(Path(live), link); err != nil {
		t.Fatal(err)
	}
	if _, err := OpenShadowRW(link, live); err == nil {
		t.Fatal("a hard link to the live database must be refused")
	}
}

func TestOpenShadowRWRefusesAHardLinkedShadowEvenOutsideTheLiveDir(t *testing.T) {
	t.Parallel()
	live := makeDataDir(t, schemaguard.PinnedVersion)
	copyPath := shadowCopyOf(t, live)
	link := filepath.Join(t.TempDir(), FileName)
	if err := os.Link(copyPath, link); err != nil {
		t.Fatal(err)
	}
	if _, err := OpenShadowRW(link, live); err == nil || !strings.Contains(err.Error(), "硬連結") {
		t.Fatalf("a shadow with Nlink != 1 must be refused, got %v", err)
	}
}

func TestOpenShadowRWRefusesASidecarThatIsALinkOrShared(t *testing.T) {
	t.Parallel()
	live := makeDataDir(t, schemaguard.PinnedVersion)
	for _, suffix := range []string{"-wal", "-shm"} {
		shadow := shadowCopyOf(t, live)
		target := filepath.Join(t.TempDir(), "target")
		if err := os.WriteFile(target, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(target, shadow+suffix); err != nil {
			t.Fatal(err)
		}
		if _, err := OpenShadowRW(shadow, live); err == nil || !strings.Contains(err.Error(), "旁檔") {
			t.Fatalf("a %s sidecar that is a symlink must be refused, got %v", suffix, err)
		}
		shadow2 := shadowCopyOf(t, live)
		if err := os.Link(target, shadow2+suffix); err != nil {
			t.Fatal(err)
		}
		if _, err := OpenShadowRW(shadow2, live); err == nil || !strings.Contains(err.Error(), "旁檔") {
			t.Fatalf("a %s sidecar with Nlink != 1 must be refused, got %v", suffix, err)
		}
	}
}

func TestOpenShadowRWRefusesARootOrHomeAncestorTempRoot(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX path semantics: volume-root ancestor and symlink resolution differ on Windows")
	}
	live := makeDataDir(t, schemaguard.PinnedVersion)
	shadow := shadowCopyOf(t, live)
	t.Setenv("TMPDIR", "/")
	if _, err := OpenShadowRW(shadow, live); err == nil || !strings.Contains(err.Error(), "暫存根是 /") {
		t.Fatalf("temp root / must be refused, got %v", err)
	}
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("TMPDIR", filepath.Dir(home))
	if _, err := OpenShadowRW(shadow, live); err == nil || !strings.Contains(err.Error(), "$HOME") {
		t.Fatalf("a temp root above $HOME must be refused, got %v", err)
	}
}

func TestOpenShadowRWRefusesAShadowInsideTheDefaultDataDir(t *testing.T) {
	live := makeDataDir(t, schemaguard.PinnedVersion)
	defDir := t.TempDir()
	shadow := filepath.Join(defDir, FileName)
	if err := os.WriteFile(shadow, mustRead(t, shadowCopyOf(t, live)), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("AM_DATA_DIR", defDir)
	if _, err := OpenShadowRW(shadow, live); err == nil || !strings.Contains(err.Error(), "預設資料目錄") {
		t.Fatalf("a shadow inside the default data dir must be refused, got %v", err)
	}
}

func TestOpenShadowRWRefusesThePercentEncodingBypass(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX path trick: %2F patient path is a syntax error, not a traversal, on Windows")
	}
	t.Parallel()
	live := makeDataDir(t, schemaguard.PinnedVersion)
	copyPath := shadowCopyOf(t, live)
	dir := filepath.Dir(copyPath)
	depth := len(strings.Split(strings.Trim(dir, "/"), "/"))
	rel := strings.ReplaceAll(strings.TrimPrefix(Path(live), "/"), "/", "%2F")
	literal := filepath.Join(dir, strings.Repeat("..%2F", depth)+rel)
	if err := os.WriteFile(literal, mustRead(t, copyPath), 0o600); err != nil {
		t.Fatal(err)
	}
	probe, err := sql.Open("sqlite", "file:"+literal+"?mode=ro")
	if err != nil {
		t.Fatal(err)
	}
	defer probe.Close()
	var opened string
	if err := probe.QueryRow("SELECT file FROM pragma_database_list WHERE name = 'main'").Scan(&opened); err != nil {
		t.Fatal(err)
	}
	if opened != Path(live) {
		t.Fatalf("premise not met: URI %q opens %q, not the live DB %q", literal, opened, Path(live))
	}
	if _, err := OpenShadowRW(literal, live); err == nil {
		t.Fatal("a percent-encoded path that the URI decodes onto the live DB must be refused")
	}
	assertDatabaseIntact(t, live)
}

func TestOpenShadowRWOpensACopyAndOnlyTheShadowIsMarked(t *testing.T) {
	t.Parallel()
	live := makeDataDir(t, schemaguard.PinnedVersion)
	sh := openShadowForTest(t, shadowCopyOf(t, live), live)
	if !IsShadow(sh) {
		t.Fatal("the shadow handle must be marked as shadow")
	}
	rw := openRWForTest(t, live)
	if IsShadow(rw) {
		t.Fatal("the formal RW handle must not be marked as shadow")
	}
}

func TestShadowAllowsCoreWritesThatTheFormalPoolRefuses(t *testing.T) {
	t.Parallel()
	live := makeDataDir(t, schemaguard.PinnedVersion)
	sh := openShadowForTest(t, shadowCopyOf(t, live), live)
	ctx := testContext()
	if _, err := sh.ExecContext(ctx, `INSERT INTO projects (id, path, label, created_at) VALUES ('p1', '/x', 'x', 't0')`); err != nil {
		t.Fatal(err)
	}
	if _, err := sh.ExecContext(ctx, `INSERT INTO bots (id, project_id, name, kind, hook_token, created_at) VALUES ('shadow-bot', 'p1', 'a', 'claude', 'h', 't0')`); err != nil {
		t.Fatalf("shadow must accept core-table writes: %v", err)
	}
	rw := openRWForTest(t, live)
	_, err := rw.ExecContext(ctx, `INSERT INTO bots (id, project_id, name, kind, hook_token, created_at) VALUES ('formal-bot', 'p1', 'a', 'claude', 'h', 't0')`)
	if err == nil || !strings.Contains(err.Error(), "not authorized") {
		t.Fatalf("formal pool must still refuse core-table writes, got %v", err)
	}
	ro := openROForTest(t, live)
	var n int
	if err := ro.QueryRow(`SELECT count(*) FROM bots WHERE id = 'shadow-bot'`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 0 {
		t.Fatal("a shadow write must never reach the live database")
	}
	assertDatabaseIntact(t, live)
}

func TestShadowStillRefusesDDLAttachAndWritePragmas(t *testing.T) {
	t.Parallel()
	live := makeDataDir(t, schemaguard.PinnedVersion)
	sh := openShadowForTest(t, shadowCopyOf(t, live), live)
	ctx := testContext()
	for _, stmt := range []string{
		"CREATE TABLE shadow_extra (a INTEGER)",
		"DROP TABLE runs",
		"ATTACH ':memory:' AS m",
		"PRAGMA user_version = 1",
	} {
		_, err := sh.ExecContext(ctx, stmt)
		if err == nil || !strings.Contains(err.Error(), "not authorized") {
			t.Fatalf("shadow must refuse %q, got %v", stmt, err)
		}
	}
}

func TestNewCoreStoreRefusesAFormalHandle(t *testing.T) {
	t.Parallel()
	live := makeDataDir(t, schemaguard.PinnedVersion)
	rw := openRWForTest(t, live)
	if _, err := NewCoreStore(rw); !errors.Is(err, ErrNotShadowHandle) {
		t.Fatalf("CoreStore must refuse a formal handle, got %v", err)
	}
}

func mustRead(t *testing.T, path string) []byte {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestDSNBuildersRefusePercentAndURIDelimiters(t *testing.T) {
	t.Parallel()
	for _, p := range []string{"/a/b%2Fc/x.sqlite3", "/a/b?c", "/a/b#c"} {
		if _, err := RWDSN(p); err == nil {
			t.Fatalf("RWDSN must refuse %q", p)
		}
		if _, err := DSN(p); err == nil {
			t.Fatalf("DSN must refuse %q", p)
		}
	}
}

func TestOpenShadowRWRefusesAShadowInsideEitherDefaultDataDirResolvedThroughSymlinks(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX path semantics: symlink resolution of the default data dir differs on Windows")
	}
	live := makeDataDir(t, schemaguard.PinnedVersion)
	base := t.TempDir()
	real := filepath.Join(base, "real")
	if err := os.Mkdir(real, 0o755); err != nil {
		t.Fatal(err)
	}
	shadow := filepath.Join(real, FileName)
	if err := os.WriteFile(shadow, mustRead(t, shadowCopyOf(t, live)), 0o600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(real, link); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", t.TempDir())
	t.Setenv("TMPDIR", base)

	t.Setenv("AM_DATA_DIR", link)
	if _, err := OpenShadowRW(shadow, live); err == nil || !strings.Contains(err.Error(), "預設資料目錄") {
		t.Fatalf("AM_DATA_DIR given as a symlink must be resolved and refused, got %v", err)
	}

	t.Setenv("AM_DATA_DIR", t.TempDir())
	homeDefault := filepath.Join(os.Getenv("HOME"), ".config")
	if err := os.MkdirAll(homeDefault, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(real, filepath.Join(homeDefault, "agents-manager")); err != nil {
		t.Fatal(err)
	}
	if _, err := OpenShadowRW(shadow, live); err == nil || !strings.Contains(err.Error(), "預設資料目錄") {
		t.Fatalf("~/.config/agents-manager given as a symlink must be resolved and refused, got %v", err)
	}
}

func TestOpenShadowRWRefusesAShadowInsideTheHomeDefaultDataDir(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX layout: live data dir is %APPDATA%/agents-manager on Windows, not ~/.config/agents-manager")
	}
	live := makeDataDir(t, schemaguard.PinnedVersion)
	home := t.TempDir()
	tmpRoot := filepath.Join(home, ".config")
	if err := os.MkdirAll(filepath.Join(tmpRoot, "agents-manager"), 0o755); err != nil {
		t.Fatal(err)
	}
	shadow := filepath.Join(tmpRoot, "agents-manager", FileName)
	if err := os.WriteFile(shadow, mustRead(t, shadowCopyOf(t, live)), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
	t.Setenv("TMPDIR", tmpRoot)
	t.Setenv("AM_DATA_DIR", t.TempDir())
	if _, err := OpenShadowRW(shadow, live); err == nil || !strings.Contains(err.Error(), "預設資料目錄") {
		t.Fatalf("a shadow inside ~/.config/agents-manager must be refused, got %v", err)
	}
}
