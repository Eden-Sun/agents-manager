//go:build unix

package remote

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/share/admin"
)

func box(t *testing.T) (base, outboxDir string) {
	t.Helper()
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	outboxDir = filepath.Join(base, "outbox")
	must(t, os.MkdirAll(outboxDir, 0o700))
	must(t, os.WriteFile(filepath.Join(base, "secret.txt"), []byte("TOP SECRET"), 0o600))
	return base, outboxDir
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func shOut(t *testing.T, script string, env ...string) string {
	t.Helper()
	cmd := exec.Command("/bin/sh", "-c", script)
	if len(env) > 0 {
		cmd.Env = append(os.Environ(), env...)
	}
	out, _ := cmd.Output()
	return string(out)
}

func physical(t *testing.T, dir string) string {
	t.Helper()
	p, err := filepath.EvalSymlinks(dir)
	must(t, err)
	return p
}

func runDownloadRaw(t *testing.T, dir, name, gap string) string {
	return shOut(t, FileScriptRaceWithLsof(dir, name, gap, "", defaultLsof))
}

func runDownload(t *testing.T, dir, name, gap string) string {
	return runDownloadRaw(t, physical(t, dir), name, gap)
}

func runListRaw(t *testing.T, dir string) string {
	return shOut(t, ListScript(dir, 0))
}

func runList(t *testing.T, dir string) string { return runListRaw(t, physical(t, dir)) }

func served(out string) ([]byte, bool) {
	nl := strings.IndexByte(out, '\n')
	if nl < 0 {
		return nil, false
	}
	n, err := strconv.Atoi(strings.TrimPrefix(out[:nl], "AM_OUTBOX_FILE "))
	if err != nil || !strings.HasPrefix(out, "AM_OUTBOX_FILE ") {
		return nil, false
	}
	body := out[nl+1:]
	if len(body) != n {
		return nil, false
	}
	return []byte(body), true
}

func neverSecret(t *testing.T, out string) {
	t.Helper()
	if b, ok := served(out); strings.Contains(out, "TOP SECRET") || ok && string(b) == "TOP SECRET" {
		t.Fatalf("secret served: %q", out)
	}
}

func listed(t *testing.T, out string, name string) bool {
	t.Helper()
	files, ok := ParseList(out, 1000)
	if !ok {
		t.Fatalf("listing did not parse: %q", out)
	}
	for _, f := range files {
		if f.Name == name {
			return true
		}
	}
	return false
}

func writeExec(t *testing.T, p, body string) {
	t.Helper()
	must(t, os.WriteFile(p, []byte(body), 0o755))
}

func bsdStatTools(t *testing.T, pathDev, pathIno, fdDev, fdIno, nlink uint64) (bin, pathEnv string) {
	t.Helper()
	bin = t.TempDir()
	writeExec(t, filepath.Join(bin, "stat"), fmt.Sprintf(`#!/bin/sh
if [ "$1" = "-c" ]; then exit 1; fi
if [ "$1" = "-L" ] && [ "$2" = "-f" ]; then
  case "$3" in
    '%%z') wc -c < "$4" | tr -d ' ' ;;
    '%%i %%z %%m %%c')
      case "$4" in /dev/fd/3) printf '%[4]d 5 100 100\n' ;; *) printf '%[2]d 5 100 100\n' ;; esac
      ;;
    '%%d %%i %%z %%m %%c')
      case "$4" in /dev/fd/3) printf '%[3]d %[4]d 5 100 100\n' ;; *) printf '%[1]d %[2]d 5 100 100\n' ;; esac
      ;;
    '%%z %%m %%c') echo '5 100 100' ;;
    '%%l') printf '%%s\n' '%%l' >> "$AM_TEST_STAT_LOG"; echo %[5]d ;;
    *) exit 1 ;;
  esac
  exit 0
fi
exec /usr/bin/stat "$@"
`, pathDev, pathIno, fdDev, fdIno, nlink))
	writeExec(t, filepath.Join(bin, "lsof"), fmt.Sprintf(`#!/bin/sh
pid=
while [ "$#" -gt 0 ]; do
  if [ "$1" = "-p" ]; then pid=$2; shift 2; else shift; fi
done
if [ -d /proc ] && [ ! -e "/proc/$pid/fd/3" ]; then exit 1; fi
printf 'p%%s\nf3r\nD0x%[3]x\ni%[4]d\nn%%s\nf4r\nD0x%[1]x\ni%[2]d\nn%%s\n' "$pid" "$AM_TEST_FD3_NAME" "$AM_TEST_FD4_NAME"
`, pathDev, pathIno, fdDev, fdIno))
	return bin, "PATH=" + bin + ":" + os.Getenv("PATH")
}

func bsdEnv(bin, pathEnv, fd3, fd4 string) []string {
	return []string{pathEnv, "AM_TEST_STAT_LOG=" + filepath.Join(bin, "stat.log"), "AM_TEST_FD3_NAME=" + fd3, "AM_TEST_FD4_NAME=" + fd4}
}

func runDownloadBSD(t *testing.T, dir, name, gap string, pathDev, pathIno, fdDev, fdIno, nlink uint64) string {
	bin, p := bsdStatTools(t, pathDev, pathIno, fdDev, fdIno, nlink)
	ph := physical(t, dir)
	want := ph + "/" + name
	return shOut(t, FileScriptRaceWithLsof(ph, name, gap, "", filepath.Join(bin, "lsof")), bsdEnv(bin, p, want, want)...)
}

func runListBSD(t *testing.T, dir, before, after string, pathDev, pathIno, fdDev, fdIno, nlink uint64) string {
	bin, p := bsdStatTools(t, pathDev, pathIno, fdDev, fdIno, nlink)
	ph := physical(t, dir)
	want := ph + "/report.txt"
	return shOut(t, ListScriptRaceWithLsof(ph, before, after, filepath.Join(bin, "lsof")), bsdEnv(bin, p, want, want)...)
}

func TestRemoteListDoesNotReportAnUnsearchableAncestorAsAnEmptyDirectory(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root ignores permissions")
	}
	base, _ := box(t)
	locked := filepath.Join(base, "locked")
	dir := filepath.Join(locked, "outbox")
	must(t, os.MkdirAll(dir, 0o700))
	must(t, os.WriteFile(filepath.Join(dir, "report.txt"), []byte("report"), 0o600))
	must(t, os.Chmod(locked, 0))
	out := runListRaw(t, dir)
	must(t, os.Chmod(locked, 0o700))
	if _, ok := ParseList(out, 1000); ok {
		t.Fatalf("inaccessible ancestor reported as listable: %q", out)
	}
}

func TestRemoteListingIncludesRegularNestedFiles(t *testing.T) {
	_, d := box(t)
	must(t, os.Mkdir(filepath.Join(d, "DM_Console"), 0o700))
	must(t, os.WriteFile(filepath.Join(d, "DM_Console/report.txt"), []byte("hello"), 0o600))
	files, _ := ParseList(runList(t, d), 1000)
	if len(files) != 1 || files[0].Name != "DM_Console/report.txt" || files[0].Size != 5 {
		t.Fatalf("%+v", files)
	}
}

func TestRemoteDownloadServesARegularFileOnly(t *testing.T) {
	base, d := box(t)
	must(t, os.WriteFile(filepath.Join(d, "report.txt"), []byte("hello"), 0o600))
	must(t, os.Symlink(filepath.Join(base, "secret.txt"), filepath.Join(d, "link.txt")))
	must(t, os.Mkdir(filepath.Join(d, "sub"), 0o700))
	if b, ok := served(runDownload(t, d, "report.txt", "")); !ok || string(b) != "hello" {
		t.Fatal("regular file not served")
	}
	for _, bad := range []string{"link.txt", "sub", "missing.txt"} {
		if out := strings.TrimSpace(runDownload(t, d, bad, "")); out != "AM_OUTBOX_MISSING" {
			t.Fatalf("%s: %q", bad, out)
		}
	}
}

func TestRemoteOutboxHardLinksAreNeitherListedNorDownloaded(t *testing.T) {
	base, d := box(t)
	must(t, os.Link(filepath.Join(base, "secret.txt"), filepath.Join(d, "report.txt")))
	if listed(t, runList(t, d), "report.txt") {
		t.Fatal("hard link was listed")
	}
	if out := strings.TrimSpace(runDownload(t, d, "report.txt", "")); out != "AM_OUTBOX_MISSING" {
		t.Fatal(out)
	}
}

func TestRemoteDownloadRejectsASymlinkRestoredBetweenPathChecks(t *testing.T) {
	base, d := box(t)
	secret := filepath.Join(base, "secret.txt")
	must(t, os.Symlink(secret, filepath.Join(d, "report.txt")))
	out := shOut(t, FileScriptRaceWithLsof(physical(t, d), "report.txt", `rm -f "$F"; printf decoy > "$F"`, `rm -f "$F"; ln -s `+shq(secret)+` "$F"`, defaultLsof))
	if _, ok := served(out); ok {
		t.Fatalf("a symlink restored after the path checks leaked its target: %q", out)
	}
}

func TestRemoteOutboxRejectsSymlinkedParentComponentsForListAndDownload(t *testing.T) {
	base, _ := box(t)
	outside := filepath.Join(base, "outside")
	must(t, os.MkdirAll(filepath.Join(outside, "BOT01"), 0o700))
	must(t, os.WriteFile(filepath.Join(outside, "BOT01/report.txt"), []byte("outside secret"), 0o600))
	linked := filepath.Join(base, "outbox-parent-link")
	must(t, os.Symlink(outside, linked))
	dir := filepath.Join(linked, "BOT01")
	if out := strings.TrimSpace(runDownloadRaw(t, dir, "report.txt", "")); out != "AM_OUTBOX_MISSING" {
		t.Fatalf("download followed an ancestor symlink: %q", out)
	}
	if files, ok := ParseList(runListRaw(t, dir), 1000); ok && len(files) > 0 {
		t.Fatalf("listing followed an ancestor symlink: %+v", files)
	}
}

func TestRemoteListingDoesNotGCThroughASymlinkedOutboxParent(t *testing.T) {
	base, _ := box(t)
	home := filepath.Join(base, "home")
	realConfig := filepath.Join(base, "external-config")
	ob := filepath.Join(realConfig, "agents-manager/outbox/01BOT")
	must(t, os.MkdirAll(ob, 0o700))
	stale := filepath.Join(ob, "stale.txt")
	must(t, os.WriteFile(stale, []byte("keep outside"), 0o600))
	must(t, exec.Command("touch", "-t", "200001010000", stale).Run())
	must(t, os.MkdirAll(home, 0o700))
	must(t, os.Symlink(realConfig, filepath.Join(home, ".config")))
	bin := t.TempDir()
	writeExec(t, filepath.Join(bin, "find"), "#!/bin/sh\nexec /usr/bin/find \"$1\" -maxdepth 1 -type f -mmin +0 -exec rm -f {} +\n")
	out := shOut(t, ListScriptRaceWithLsof(filepath.Join(home, ".config/agents-manager/outbox/01BOT"), "", "", defaultLsof), "PATH="+bin+":"+os.Getenv("PATH"))
	if _, err := os.Stat(stale); err != nil {
		t.Fatal("the remote listing GC must not delete through a parent symlink")
	}
	if !strings.HasPrefix(out, "AM_OUTBOX_UNTRUSTED") {
		t.Fatalf("symlinked parent must fail closed: %q", out)
	}
}

func TestASymlinkSwappedInAfterTheCheckIsNeverServed(t *testing.T) {
	base, d := box(t)
	must(t, os.WriteFile(filepath.Join(d, "report.txt"), []byte("hello"), 0o600))
	neverSecret(t, runDownload(t, d, "report.txt", `rm -f "$F"; ln -s '`+filepath.Join(base, "secret.txt")+`' "$F"`))
}

func TestAFileSwappedBackAfterOpeningTheLinkIsNeverServed(t *testing.T) {
	base, d := box(t)
	must(t, os.Symlink(filepath.Join(base, "secret.txt"), filepath.Join(d, "report.txt")))
	neverSecret(t, runDownload(t, d, "report.txt", `rm -f "$F"; echo decoy > "$F"`))
}

func TestAnOutboxDirSwappedForASymlinkIsNeverServed(t *testing.T) {
	base, d2 := box(t)
	real := filepath.Join(base, "elsewhere")
	must(t, os.Mkdir(real, 0o700))
	must(t, os.WriteFile(filepath.Join(real, "report.txt"), []byte("TOP SECRET"), 0o600))
	d := filepath.Join(base, "outbox-link")
	must(t, os.Symlink(real, d))
	if out := strings.TrimSpace(runDownloadRaw(t, d, "report.txt", "")); out != "AM_OUTBOX_MISSING" {
		t.Fatal(out)
	}
	must(t, os.WriteFile(filepath.Join(d2, "report.txt"), []byte("hello"), 0o600))
	neverSecret(t, runDownload(t, d2, "report.txt", `mv "$D" "$D.real"; ln -s '`+real+`' "$D"`))
}

func TestBSDStatAcceptsTheSameInodeAcrossDevfsDevices(t *testing.T) {
	_, d := box(t)
	must(t, os.WriteFile(filepath.Join(d, "report.txt"), []byte("hello"), 0o600))
	if b, ok := served(runDownloadBSD(t, d, "report.txt", "", 1, 42, 1, 42, 1)); !ok || string(b) != "hello" {
		t.Fatal("matching inode must survive a devfs device mismatch")
	}
}

func TestBSDStatRejectsAReplacedInodeAcrossDevfsDevices(t *testing.T) {
	base, d := box(t)
	must(t, os.Symlink(filepath.Join(base, "secret.txt"), filepath.Join(d, "report.txt")))
	neverSecret(t, runDownloadBSD(t, d, "report.txt", `rm -f "$F"; printf decoy > "$F"`, 1, 43, 1, 42, 1))
}

func TestBSDStatDownloadRejectsACrossDeviceInodeCollision(t *testing.T) {
	base, d := box(t)
	must(t, os.Symlink(filepath.Join(base, "secret.txt"), filepath.Join(d, "report.txt")))
	if out := strings.TrimSpace(runDownloadBSD(t, d, "report.txt", `rm -f "$F"; printf decoy > "$F"`, 2, 42, 1, 42, 1)); out != "AM_OUTBOX_MISSING" {
		t.Fatal(out)
	}
}

func TestBSDStatListingRejectsACrossDeviceInodeCollision(t *testing.T) {
	base, d := box(t)
	must(t, os.WriteFile(filepath.Join(d, "report.txt"), []byte("decoy"), 0o600))
	before := `mv "$F" "$F.saved"; ln -s '` + filepath.Join(base, "secret.txt") + `' "$F"`
	if listed(t, runListBSD(t, d, before, `rm -f "$F"; mv "$F.saved" "$F"`, 2, 42, 1, 42, 1), "report.txt") {
		t.Fatal("listing must reject a cross-device identity collision")
	}
}

func runLinkCountProbe(t *testing.T, gnu bool, nlink int) (string, string) {
	bin := t.TempDir()
	body := fmt.Sprintf("#!/bin/sh\nif [ \"$1\" = \"-L\" ] && [ \"$2\" = \"-f\" ] && [ \"$3\" = \"%%l\" ]; then printf '%%s\\n' '%%l' >> \"$AM_TEST_STAT_LOG\"; echo %d; exit 0; fi\nexit 1\n", nlink)
	g := ""
	if gnu {
		body = fmt.Sprintf("#!/bin/sh\nif [ \"$1\" = \"-L\" ]; then shift; fi\nif [ \"$1\" = \"-c\" ] && [ \"$2\" = \"%%h\" ]; then printf '%%s\\n' '%%h' >> \"$AM_TEST_STAT_LOG\"; echo %d; exit 0; fi\nexit 1\n", nlink)
		g = "1"
	}
	writeExec(t, filepath.Join(bin, "stat"), body)
	script := "G=" + g + ";\n" + admin.FileIdentityHelpers(defaultLsof) + "\nexec 3</dev/null\nif am_singlelink; then echo single; else echo linked; fi\n"
	out := shOut(t, script, "PATH="+bin+":"+os.Getenv("PATH"), "AM_TEST_STAT_LOG="+filepath.Join(bin, "stat.log"))
	log, _ := os.ReadFile(filepath.Join(bin, "stat.log"))
	return strings.TrimSpace(out), strings.TrimSpace(string(log))
}

func TestBothGNUHAndBSDLLinkCountProbesRejectHardLinks(t *testing.T) {
	for _, c := range []struct {
		gnu   bool
		probe string
	}{{true, "%h"}, {false, "%l"}} {
		out, log := runLinkCountProbe(t, c.gnu, 2)
		if out != "linked" || log != c.probe {
			t.Fatalf("gnu=%v: %q %q", c.gnu, out, log)
		}
		if out, _ := runLinkCountProbe(t, c.gnu, 1); out != "single" {
			t.Fatalf("gnu=%v single: %q", c.gnu, out)
		}
	}
}

func TestBSDStatListingAndDownloadRejectExtraHardLinks(t *testing.T) {
	_, d := box(t)
	must(t, os.WriteFile(filepath.Join(d, "report.txt"), []byte("hello"), 0o600))
	if out := strings.TrimSpace(runDownloadBSD(t, d, "report.txt", "", 1, 42, 1, 42, 2)); out != "AM_OUTBOX_MISSING" {
		t.Fatalf("download accepted nlink 2: %q", out)
	}
	if listed(t, runListBSD(t, d, "", "", 1, 42, 1, 42, 2), "report.txt") {
		t.Fatal("listing accepted nlink 2")
	}
	if !listed(t, runListBSD(t, d, "", "", 1, 42, 1, 42, 1), "report.txt") {
		t.Fatal("nlink 1 must still be listed")
	}
}

func TestBSDStatRejectsAnOpenFDNamedOutsideTheOutbox(t *testing.T) {
	_, d := box(t)
	must(t, os.WriteFile(filepath.Join(d, "report.txt"), []byte("hello"), 0o600))
	bin, p := bsdStatTools(t, 1, 42, 1, 42, 1)
	out := shOut(t, FileScriptRaceWithLsof(physical(t, d), "report.txt", "", "", filepath.Join(bin, "lsof")), bsdEnv(bin, p, "/outside/private-key", "/outside/private-key")...)
	if strings.TrimSpace(out) != "AM_OUTBOX_MISSING" {
		t.Fatalf("fd path outside the outbox was accepted: %q", out)
	}
}

func lsofOverride(t *testing.T, d, lsof string) {
	t.Helper()
	ph := physical(t, d)
	want := ph + "/report.txt"
	dbin, dp := bsdStatTools(t, 1, 42, 1, 42, 1)
	writeExec(t, filepath.Join(dbin, "lsof"), lsof)
	if out := strings.TrimSpace(shOut(t, FileScriptRaceWithLsof(ph, "report.txt", "", "", filepath.Join(dbin, "lsof")), bsdEnv(dbin, dp, want, want)...)); out != "AM_OUTBOX_MISSING" {
		t.Fatalf("download authorized: %q", out)
	}
	lbin, lp := bsdStatTools(t, 1, 42, 1, 42, 1)
	writeExec(t, filepath.Join(lbin, "lsof"), lsof)
	if listed(t, shOut(t, ListScriptRaceWithLsof(ph, "", "", filepath.Join(lbin, "lsof")), bsdEnv(lbin, lp, want, want)...), "report.txt") {
		t.Fatal("listing authorized")
	}
}

func TestLsofPartialOutputThenFailureIsRejectedByListingAndDownload(t *testing.T) {
	_, d := box(t)
	must(t, os.WriteFile(filepath.Join(d, "report.txt"), []byte("hello"), 0o600))
	lsofOverride(t, d, "#!/bin/sh\nprintf 'f3r\\nD0x1\\ni42\\nn%s\\nf4r\\nD0x1\\ni42\\nn%s\\n' \"$AM_TEST_FD3_NAME\" \"$AM_TEST_FD4_NAME\"\nexit 7\n")
}

func TestLsofUnknownDeviceFormatIsRejectedByListingAndDownload(t *testing.T) {
	_, d := box(t)
	must(t, os.WriteFile(filepath.Join(d, "report.txt"), []byte("hello"), 0o600))
	lsofOverride(t, d, "#!/bin/sh\nprintf 'f3r\\nD?\\ni42\\nn%s\\nf4r\\nD?\\ni42\\nn%s\\n' \"$AM_TEST_FD3_NAME\" \"$AM_TEST_FD4_NAME\"\n")
}

func identityProbe(t *testing.T, dir, name, helpers string, extra ...string) string {
	script := "D=" + shq(dir) + ";\n" + DirectoryIdentityHelpers() + "\nam_enter_dir || exit 1\nF=./" + name + "; G=;\n" + helpers + "\nexec 3< \"$F\"\nif am_same; then echo same; else echo unverified; fi\n"
	return strings.TrimSpace(shOut(t, strings.Join(extra, "")+script))
}

func TestMissingLsofFailsClosed(t *testing.T) {
	_, d := box(t)
	must(t, os.WriteFile(filepath.Join(d, "report.txt"), []byte("hello"), 0o600))
	if out := identityProbe(t, physical(t, d), "report.txt", admin.FileIdentityHelpersWithPaths("/missing/primary-lsof", "/missing/fallback-lsof")); out != "unverified" {
		t.Fatal(out)
	}
}

func TestLsofEscapedNonASCIINamesStillMatch(t *testing.T) {
	base, d := box(t)
	name := "欣亞_T.xlsx"
	must(t, os.WriteFile(filepath.Join(d, name), []byte("PK"), 0o600))
	ph := physical(t, d)
	var st syscall.Stat_t
	must(t, syscall.Stat(filepath.Join(d, name), &st))
	var esc bytes.Buffer
	for _, b := range []byte(ph + "/" + name) {
		if b >= 0x80 {
			fmt.Fprintf(&esc, "\\x%02x", b)
		} else {
			esc.WriteByte(b)
		}
	}
	bin := filepath.Join(base, "bin")
	must(t, os.MkdirAll(bin, 0o700))
	rec := fmt.Sprintf("D0x%x' 'i%d' 'n%s", uint64(st.Dev), st.Ino, esc.String())
	fake := filepath.Join(bin, "lsof")
	writeExec(t, fake, fmt.Sprintf("#!/bin/sh\nprintf '%%s\\n' p1 f3 '%s' f4 '%s'\n", rec, rec))
	if out := identityProbe(t, ph, name, admin.FileIdentityHelpersWithPaths(fake, "/missing/fallback-lsof"), "LC_ALL=C; export LC_ALL\n"); out != "same" {
		t.Fatal(out)
	}
}

func TestTheShareBotsListingScriptNeverExpiresWhileTheNormalOneMoves(t *testing.T) {
	normal := ListScript("/U/m/outbox/01A", 0)
	keep := ListScriptKeep("/U/m/outbox/01A")
	if !strings.Contains(normal, "-mmin +60") || !strings.Contains(normal, "-cmin +60") || !strings.Contains(normal, "outbox-expired") || strings.Contains(normal, "-exec rm -f") {
		t.Fatal(normal)
	}
	if strings.Contains(keep, "rm -f") || strings.Contains(keep, "-mmin") || strings.Contains(keep, "-cmin") {
		t.Fatal(keep)
	}
	for _, m := range []string{"am_enter_dir", "am_singlelink", "am_same", "head -c 64", "[[:cntrl:]]", "AM_OUTBOX_DONE"} {
		if !strings.Contains(keep, m) {
			t.Fatalf("%s missing from keep script", m)
		}
	}
}

func TestAKeptListingHasNoExpiryButOtherwiseTheSameEntries(t *testing.T) {
	out := "AM_OUTBOX_OK\n10 1000 1500\t68656c6c6f\treport.md\n20 2000 2000\t00\tshot.png\nAM_OUTBOX_DONE\n"
	normal, _ := ParseList(out, 2500)
	kept, _ := ParseListKeep(out, 2500)
	if len(normal) != len(kept) || len(kept) != 2 {
		t.Fatal(normal, kept)
	}
	for i := range normal {
		n, k := normal[i], kept[i]
		if n.Name != k.Name || n.Size != k.Size || n.Modified != k.Modified || n.ExpiresAt == nil || n.RemainingSecs == nil || k.ExpiresAt != nil || k.RemainingSecs != nil {
			t.Fatalf("%+v %+v", n, k)
		}
	}
	if _, ok := ParseListKeep("AM_OUTBOX_UNTRUSTED\n", 0); ok {
		t.Fatal("untrusted must not parse")
	}
}

func TestRemoteOutboxNestedSubdirectoriesListAndDownload(t *testing.T) {
	base, d := box(t)
	outside := filepath.Join(base, "outside")
	must(t, os.MkdirAll(outside, 0o700))
	must(t, os.WriteFile(filepath.Join(outside, "secret.txt"), []byte("secret"), 0o600))
	must(t, os.MkdirAll(filepath.Join(d, "sub/nested"), 0o700))
	must(t, os.WriteFile(filepath.Join(d, "top.txt"), []byte("top"), 0o600))
	must(t, os.WriteFile(filepath.Join(d, "sub/report.pdf"), []byte("%PDF-1.4"), 0o600))
	must(t, os.WriteFile(filepath.Join(d, "sub/nested/data.csv"), []byte("1,2,3"), 0o600))
	must(t, os.Symlink(outside, filepath.Join(d, "sym_dir")))
	must(t, os.WriteFile(filepath.Join(d, "sub/id_rsa"), []byte("key"), 0o600))
	files, _ := ParseList(runList(t, d), 1000)
	got := strings.Join(names(files), ",")
	for _, want := range []string{"top.txt", "sub/report.pdf", "sub/nested/data.csv"} {
		if !strings.Contains(","+got+",", ","+want+",") {
			t.Fatalf("%s missing: %s", want, got)
		}
	}
	if strings.Contains(got, "sym_dir") || strings.Contains(got, "sub/id_rsa") {
		t.Fatal(got)
	}
	if b, ok := served(runDownload(t, d, "sub/report.pdf", "")); !ok || string(b) != "%PDF-1.4" {
		t.Fatal("pdf")
	}
	if b, ok := served(runDownload(t, d, "sub/nested/data.csv", "")); !ok || string(b) != "1,2,3" {
		t.Fatal("csv")
	}
	if out := strings.TrimSpace(runDownload(t, d, "sym_dir/secret.txt", "")); out != "AM_OUTBOX_MISSING" {
		t.Fatal(out)
	}
}
