package herdrshim

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/killguard"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/localfs"
)

const (
	rustCargoShimSource = "../../../crates/am-base/src/cargo_shim.rs"
	rustKillShimSource  = "../../../crates/am-base/src/kill_shim.rs"
	rustKillGuardSource = "../../../crates/am-base/src/kill_guard.rs"
)

func rustRawLiteral(t *testing.T, path, open, closer string) string {
	t.Helper()
	src, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	s := string(src)
	start := strings.Index(s, open)
	if start < 0 {
		t.Fatalf("%q not found in %s", open, path)
	}
	start += len(open)
	end := strings.Index(s[start:], closer)
	if end < 0 {
		t.Fatalf("end %q not found in %s", closer, path)
	}
	return s[start : start+end]
}

func TestCargoShimMatchesRustSourceLiteral(t *testing.T) {
	want := rustRawLiteral(t, rustCargoShimSource, `pub const SHIM_SH: &str = r##"`, `"##;`)
	if got := CargoShim(); got != want {
		t.Fatalf("embedded cargo shim drifted from crates/am-base/src/cargo_shim.rs SHIM_SH (len %d vs %d)", len(got), len(want))
	}
}

func TestKillShimTemplateMatchesRustSourceLiteral(t *testing.T) {
	want := rustRawLiteral(t, rustKillShimSource, `const TEMPLATE: &str = r####"`, `"####;`)
	if killShimTemplate != want {
		t.Fatalf("embedded kill shim template drifted from crates/am-base/src/kill_shim.rs TEMPLATE (len %d vs %d)", len(killShimTemplate), len(want))
	}
}

func TestKillShimFilledFromRustConstants(t *testing.T) {
	howTo := rustRawLiteral(t, rustKillGuardSource, `pub const HOW_TO: &str = "`, `";`)
	if killguard.HowTo != howTo {
		t.Fatalf("killguard.HowTo drifted from kill_guard.rs HOW_TO:\n got %q\nwant %q", killguard.HowTo, howTo)
	}
	if strings.Contains(howTo, "'") {
		t.Fatal("HOW_TO is single-quoted in the shim template and must not contain a single quote")
	}
	if !strings.Contains(mustReadTestFile(t, rustKillShimSource), "pub const DENIED_EXIT: i32 = 2;") {
		t.Fatal("kill_shim.rs DENIED_EXIT is no longer 2")
	}
	if killDeniedExit != 2 {
		t.Fatalf("killDeniedExit = %d, want 2", killDeniedExit)
	}
	want := strings.NewReplacer("@AM_HOW_TO@", howTo, "@AM_DENIED_EXIT@", "2").Replace(rustRawLiteral(t, rustKillShimSource, `const TEMPLATE: &str = r####"`, `"####;`))
	if got := KillShim(); got != want {
		t.Fatalf("KillShim() does not match the Rust template with HOW_TO and DENIED_EXIT filled in (len %d vs %d)", len(got), len(want))
	}
	if strings.Contains(KillShim(), "@AM_") {
		t.Fatal("KillShim() left a placeholder unfilled")
	}
}

func TestKillShimDeniesUnderItsNameAndExitsTwo(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("posix sh")
	}
	dir := t.TempDir()
	for _, name := range []string{NamePkill, NameKillall} {
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, []byte(KillShim()), 0o755); err != nil {
			t.Fatal(err)
		}
		out, err := exec.Command(path, "-f", "node").CombinedOutput()
		exitErr, ok := err.(*exec.ExitError)
		if !ok || exitErr.ExitCode() != killDeniedExit {
			t.Fatalf("%s: want exit %d, got err=%v out=%q", name, killDeniedExit, err, out)
		}
		if !strings.Contains(string(out), "擋下 "+name) || !strings.Contains(string(out), killguard.HowTo) {
			t.Fatalf("%s: denial message = %q", name, out)
		}
	}
}

func TestShimsOrderMatchesRustShimsFunction(t *testing.T) {
	var names []string
	for _, sh := range Shims() {
		names = append(names, sh.Name)
	}
	if got, want := strings.Join(names, " "), "herdr cargo pkill killall agm muse"; got != want {
		t.Fatalf("shim names = %q, want %q (crates/am-base/src/shim_refresh.rs shims())", got, want)
	}
}

func TestInstallLocalWritesNamedShimsExecutable(t *testing.T) {
	bot := t.TempDir()
	bin := filepath.Join(bot, "bin")
	got, err := InstallLocal(context.Background(), localfs.New(), bot, []string{NameHerdr, NameAgm})
	if err != nil {
		t.Fatal(err)
	}
	if got != bin {
		t.Fatalf("dir = %q, want %q", got, bin)
	}
	for name, content := range map[string]string{NameHerdr: HerdrShim(), NameAgm: AgmShim()} {
		assertInstalledShim(t, filepath.Join(bin, name), content)
	}
	if _, err := os.Stat(filepath.Join(bin, NameCargo)); !os.IsNotExist(err) {
		t.Fatalf("cargo was not requested but exists: %v", err)
	}
}

func TestInstallLocalRejectsUnknownName(t *testing.T) {
	bot := t.TempDir()
	if _, err := InstallLocal(context.Background(), localfs.New(), bot, []string{"nope"}); err == nil {
		t.Fatal("an unknown shim name must fail")
	}
}

func TestRefreshAllReplacesStaleShimsOfStartedBot(t *testing.T) {
	data := t.TempDir()
	bin := seedTestBotBin(t, data, "b1")
	writeTestShim(t, filepath.Join(bin, NameHerdr), "old herdr\n", 0o755)
	writeTestShim(t, filepath.Join(bin, NameCargo), "old cargo\n", 0o755)
	got := RefreshAll(context.Background(), localfs.New(), data)
	if len(got.Failed) != 0 {
		t.Fatalf("failed = %+v", got.Failed)
	}
	want := []string{"b1/herdr", "b1/cargo", "b1/pkill", "b1/killall", "b1/agm"}
	if strings.Join(got.Changed, " ") != strings.Join(want, " ") {
		t.Fatalf("changed = %v, want %v", got.Changed, want)
	}
	assertInstalledShim(t, filepath.Join(bin, NameHerdr), HerdrShim())
	assertInstalledShim(t, filepath.Join(bin, NameCargo), CargoShim())
	assertInstalledShim(t, filepath.Join(bin, NamePkill), KillShim())
	assertInstalledShim(t, filepath.Join(bin, NameKillall), KillShim())
	assertInstalledShim(t, filepath.Join(bin, NameAgm), AgmShim())
	again := RefreshAll(context.Background(), localfs.New(), data)
	if len(again.Changed) != 0 || len(again.Failed) != 0 {
		t.Fatalf("second refresh must change nothing, got %+v", again)
	}
}

func TestRefreshAllDoesNotCreateShimsForBotWithoutHerdr(t *testing.T) {
	data := t.TempDir()
	bin := filepath.Join(data, "bots", "b1", "bin")
	if err := os.MkdirAll(bin, 0o755); err != nil {
		t.Fatal(err)
	}
	writeTestShim(t, filepath.Join(bin, NameAgm), "old agm\n", 0o755)
	if err := os.MkdirAll(filepath.Join(data, "bots", "b2"), 0o755); err != nil {
		t.Fatal(err)
	}
	got := RefreshAll(context.Background(), localfs.New(), data)
	if strings.Join(got.Changed, " ") != "b1/agm" {
		t.Fatalf("changed = %v, want only b1/agm (herdr absent: the agm refresh is not gated on it)", got.Changed)
	}
	if _, err := os.Stat(filepath.Join(bin, NameHerdr)); !os.IsNotExist(err) {
		t.Fatalf("herdr must not be created by refresh: %v", err)
	}
	if _, err := os.Stat(filepath.Join(data, "bots", "b2", "bin")); !os.IsNotExist(err) {
		t.Fatalf("bin must not be created for a bot that never had one: %v", err)
	}
}

func TestRefreshAllRepairsModeOfCurrentShim(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("posix mode bits")
	}
	data := t.TempDir()
	bin := seedTestBotBin(t, data, "b1")
	writeTestShim(t, filepath.Join(bin, NameHerdr), HerdrShim(), 0o644)
	got := RefreshAll(context.Background(), localfs.New(), data)
	if len(got.Failed) != 0 {
		t.Fatalf("failed = %+v", got.Failed)
	}
	if !contains(got.Changed, "b1/herdr") {
		t.Fatalf("a current shim without its exec bit must be reported as repaired: %v", got.Changed)
	}
	assertInstalledShim(t, filepath.Join(bin, NameHerdr), HerdrShim())
}

func TestRefreshAllReportsShimThatCannotBeReplaced(t *testing.T) {
	data := t.TempDir()
	bin := seedTestBotBin(t, data, "b1")
	writeTestShim(t, filepath.Join(bin, NameHerdr), "old herdr\n", 0o755)
	if err := os.Mkdir(filepath.Join(bin, NameCargo), 0o755); err != nil {
		t.Fatal(err)
	}
	got := RefreshAll(context.Background(), localfs.New(), data)
	if len(got.Failed) != 1 || got.Failed[0].Who != "b1/cargo" || got.Failed[0].Error == "" {
		t.Fatalf("failed = %+v, want exactly b1/cargo with an error", got.Failed)
	}
	if !contains(got.Changed, "b1/herdr") {
		t.Fatalf("the other shims must still be refreshed: %+v", got)
	}
	assertInstalledShim(t, filepath.Join(bin, NameHerdr), HerdrShim())
}

func seedTestBotBin(t *testing.T, data, bot string) string {
	t.Helper()
	bin := filepath.Join(data, "bots", bot, "bin")
	if err := os.MkdirAll(bin, 0o755); err != nil {
		t.Fatal(err)
	}
	return bin
}

func writeTestShim(t *testing.T, path, content string, mode os.FileMode) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), mode); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, mode); err != nil {
		t.Fatal(err)
	}
}

func assertInstalledShim(t *testing.T, path, content string) {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != content {
		t.Fatalf("%s content drifted (len %d vs %d)", path, len(data), len(content))
	}
	if runtime.GOOS != "windows" {
		st, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		if st.Mode().Perm() != 0o755 {
			t.Fatalf("%s mode = %s, want 0755", path, strconv.FormatUint(uint64(st.Mode().Perm()), 8))
		}
	}
}

func mustReadTestFile(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}
