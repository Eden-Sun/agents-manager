package remote

import (
	"encoding/hex"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/outbox"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/share/admin"
)

func TestTheRemoteDirSitsUnderTheInstanceRootAndOnlyTakesULIDs(t *testing.T) {
	eq := func(home, inst string, has bool, id, want string) {
		t.Helper()
		got, ok := RemoteDir(home, inst, has, id)
		if want == "" {
			if ok {
				t.Fatalf("%q %q accepted: %q", home, id, got)
			}
			return
		}
		if !ok || got != want {
			t.Fatalf("%q %q: %q %v", home, id, got, ok)
		}
	}
	eq("/Users/m", "", false, "01ABC", "/Users/m/.config/agents-manager/outbox/01ABC")
	eq("/Users/m/", "", false, "01ABC", "/Users/m/.config/agents-manager/outbox/01ABC")
	eq("relative-home", "", false, "01ABC", "")
	eq("/Users/m\nlink", "", false, "01ABC", "")
	eq("/Users/m", "iso", true, "01ABC", "/Users/m/.config/agents-manager/instances/iso/outbox/01ABC")
	eq("/Users/m", "", false, "../x", "")
	eq("", "", false, "01ABC", "")
}

func names(files []Entry) []string {
	out := []string{}
	for _, f := range files {
		out = append(out, f.Name)
	}
	return out
}

func TestTheListingDropsSecretsAndSortsNewestFirst(t *testing.T) {
	pem := hex.EncodeToString([]byte("-----BEGIN PRIVATE KEY-----"))
	sqlite := hex.EncodeToString([]byte("SQLite format 3\x00"))
	out := fmt.Sprintf("AM_OUTBOX_OK\n10 1000\t68656c6c6f\treport.md\n20 2000\t00\tshot.png\n5 3000\t%s\tlooks-innocent.txt\n5 3000\t%s\tdata.bin\n7 3000\t00\tid_rsa\n9 3000\t00\tprod.sqlite3\nbroken line\nAM_OUTBOX_DONE\n", pem, sqlite)
	files, ok := ParseList(out, 2500)
	if !ok || strings.Join(names(files), ",") != "shot.png,report.md" {
		t.Fatalf("%v", names(files))
	}
	if *files[0].RemainingSecs != 2000+outbox.TTLSecs-2500 || *files[1].ExpiresAt != 1000+outbox.TTLSecs {
		t.Fatalf("%+v", files)
	}
	for _, s := range []string{"AM_OUTBOX_UNTRUSTED\n", "", "AM_OUTBOX_OK\n"} {
		if _, ok := ParseList(s, 0); ok {
			t.Fatalf("%q parsed", s)
		}
	}
	if f, ok := ParseList("AM_OUTBOX_OK\nAM_OUTBOX_DONE\n", 0); !ok || len(f) != 0 {
		t.Fatal("empty listing")
	}
}

func TestRemoteListParserRejectsForgedPathRecords(t *testing.T) {
	rec := func(name string) string { return "AM_OUTBOX_OK\n10 1000 1000\t00\t" + name + "\nAM_OUTBOX_DONE\n" }
	if f, _ := ParseList(rec("private/report.md"), 1000); len(f) != 1 || f[0].Name != "private/report.md" {
		t.Fatalf("%+v", f)
	}
	deep := strings.Repeat("d/", walkMaxDepth+1) + "f.txt"
	for _, bad := range []string{"../report.md", "a/../report.md", "/etc/passwd", "a//b.md", "a/.hidden/b.md", ".env", "a/id_rsa", "a/key.pem", "a/", deep} {
		if f, _ := ParseList(rec(bad), 1000); len(f) != 0 {
			t.Fatalf("%q accepted", bad)
		}
	}
}

func TestARemoteFileExpiresFromTheLaterOfMtimeAndCtime(t *testing.T) {
	files, _ := ParseList("AM_OUTBOX_OK\n10 1000 3000\t00\tmoved-in.pdf\n10 2000 1500\t00\tclock-skew.txt\nAM_OUTBOX_DONE\n", 3100)
	by := map[string]Entry{}
	for _, f := range files {
		by[f.Name] = f
	}
	if by["moved-in.pdf"].Modified != 1000 || *by["moved-in.pdf"].ExpiresAt != 3000+outbox.TTLSecs || *by["clock-skew.txt"].ExpiresAt != 2000+outbox.TTLSecs {
		t.Fatalf("%+v", by)
	}
}

func TestDownloadsTakeOnePlainNameInsideTheOutbox(t *testing.T) {
	d := "/Users/m/.config/agents-manager/outbox/01ABC"
	for req, want := range map[string]string{"report.md": "report.md", d + "/report.md": "report.md", "sub/x.txt": "sub/x.txt", d + "/sub/x.txt": "sub/x.txt"} {
		if got, ok := SafeName(d, req); !ok || got != want {
			t.Fatalf("%q: %q", req, got)
		}
	}
	for _, bad := range []string{"../x", "sub/../x", "sub/.hidden", ".env", "", "/etc/passwd", "key.pem", "a\nb", "prod.sqlite3", "sub/id_rsa"} {
		if _, ok := SafeName(d, bad); ok {
			t.Fatalf("%q accepted", bad)
		}
	}
}

func TestTheScriptsQuoteTheirPathsAndSayWhenTheyAreDone(t *testing.T) {
	s := ListScript("/U/m x/outbox/01A")
	if !strings.Contains(s, "D='/U/m x/outbox/01A'") || !strings.Contains(s, "-mmin +60") || !strings.Contains(s, "-cmin +60") || !strings.Contains(s, `printf '%s\t%s\t%s\n'`) {
		t.Fatal(s)
	}
	f := FileScript("/U/o", "it's.md")
	if !strings.Contains(f, `F=./'it'\''s.md'`) || !strings.Contains(f, "am_enter_dir") || !strings.Contains(f, fmt.Sprintf("-gt %d", outbox.MaxBytes)) || !strings.Contains(f, `3< "$F"`) {
		t.Fatal(f)
	}
	g := FileScript("/U/o", "x")
	if !strings.Contains(g, "AM_OUTBOX_FILE %s") || !strings.Contains(g, `head -c "$sz" <&3`) || strings.Contains(g, "base64") {
		t.Fatal(g)
	}
}

func sandbox(t *testing.T) string {
	t.Helper()
	base := t.TempDir()
	if err := os.MkdirAll(filepath.Join(base, "outbox"), 0o700); err != nil {
		t.Fatal(err)
	}
	return base
}

func runSh(t *testing.T, script string) string {
	t.Helper()
	out, _ := exec.Command("/bin/sh", "-c", script).Output()
	return string(out)
}

func TestRemoteListScriptDoesNotClaimSuccessForAnUnreadableOutbox(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root ignores permissions")
	}
	base := sandbox(t)
	dir := filepath.Join(base, "outbox")
	os.WriteFile(filepath.Join(dir, "report.txt"), []byte("report"), 0o600)
	os.Chmod(dir, 0)
	out := runSh(t, ListScript(dir))
	os.Chmod(dir, 0o700)
	if _, ok := ParseList(out, 1000); ok {
		t.Fatalf("unreadable outbox listed: %q", out)
	}
	missing, ok := ParseList(runSh(t, ListScript(filepath.Join(base, "not-created"))), 1000)
	if !ok || len(missing) != 0 {
		t.Fatal("missing path must be an empty list")
	}
}

func TestRemoteListScriptCannotTurnAControlFilenameIntoExtraRecords(t *testing.T) {
	dir := filepath.Join(sandbox(t), "outbox")
	os.WriteFile(filepath.Join(dir, "noise.txt\n10 1000 1000\t00\tspoofed.txt"), []byte("x"), 0o600)
	os.WriteFile(filepath.Join(dir, "ok.txt"), []byte("hello"), 0o600)
	out := runSh(t, ListScript(dir))
	files, ok := ParseList(out, 1000)
	if !ok || strings.Join(names(files), ",") != "ok.txt" {
		t.Fatalf("%q %v", out, names(files))
	}
}

func TestTheDownloadScriptServesTheRawBytesAndRefusesALink(t *testing.T) {
	dir := filepath.Join(sandbox(t), "outbox")
	os.WriteFile(filepath.Join(dir, "a.bin"), []byte("ab\x00c"), 0o600)
	if out := runSh(t, FileScript(dir, "a.bin")); out != "AM_OUTBOX_FILE 4\nab\x00c" {
		t.Fatalf("%q", out)
	}
	os.Symlink("/etc/hostname", filepath.Join(dir, "l.txt"))
	if out := runSh(t, FileScript(dir, "l.txt")); out != "AM_OUTBOX_MISSING\n" {
		t.Fatalf("%q", out)
	}
}

const rustSrc = "../../../../crates/am-base/src/outbox_remote.rs"

func rustFn(t *testing.T, src, name string) string {
	t.Helper()
	i := strings.Index(src, "fn "+name+"(")
	if i < 0 {
		t.Fatalf("fn %s not found", name)
	}
	rest := src[i:]
	if j := regexp.MustCompile(`\n(pub(\([a-z]+\))? )?(async )?fn |\n#\[`).FindStringIndex(rest[1:]); j != nil {
		rest = rest[:j[0]+1]
	}
	return rest
}

var rawLiteral = regexp.MustCompile(`(?s)r#"(.*?)"#`)

func rustFormat(tpl string, args map[string]string) string {
	var b strings.Builder
	for i := 0; i < len(tpl); i++ {
		switch {
		case strings.HasPrefix(tpl[i:], "{{"):
			b.WriteByte('{')
			i++
		case strings.HasPrefix(tpl[i:], "}}"):
			b.WriteByte('}')
			i++
		case tpl[i] == '{':
			j := strings.IndexByte(tpl[i:], '}')
			b.WriteString(args[tpl[i+1:i+j]])
			i += j
		default:
			b.WriteByte(tpl[i])
		}
	}
	return b.String()
}

func unescapeRust(s string) string {
	return strings.NewReplacer(`\\`, `\`, `\n`, "\n", `\t`, "\t", `\"`, `"`).Replace(s)
}

func TestScriptsAreTheRustTemplatesVerbatim(t *testing.T) {
	raw, err := os.ReadFile(rustSrc)
	if err != nil {
		t.Fatal(err)
	}
	src := string(raw)
	dirHelpers := rawLiteral.FindStringSubmatch(rustFn(t, src, "directory_identity_helpers"))[1]
	if dirHelpers != DirectoryIdentityHelpers() {
		t.Fatal("directory_identity_helpers drifted")
	}
	gcLit := regexp.MustCompile(`(?s)format!\(\s*"(if ! find .*?)",\s*ttl_min`).FindStringSubmatch(rustFn(t, src, "list_script_inner"))
	if gcLit == nil {
		t.Fatal("gc literal not found")
	}
	gc := rustFormat(unescapeRust(gcLit[1]), map[string]string{"ttl_min": fmt.Sprint(outbox.TTLSecs / 60)})
	listTpl := rawLiteral.FindStringSubmatch(rustFn(t, src, "list_script_inner"))[1]
	fileTpl := rawLiteral.FindStringSubmatch(rustFn(t, src, "file_script_race_with_lsof"))[1]
	for _, c := range []struct{ dir, before, after, lsof string }{{"/U/m x/o/01A", "", "", defaultLsof}, {"/it's", "B", "A", "/x/lsof"}} {
		args := map[string]string{"d": shq(c.dir), "gc": gc, "before_open": c.before, "after_open": c.after, "helpers": admin.FileIdentityHelpers(c.lsof), "dir_helpers": DirectoryIdentityHelpers()}
		if want := rustFormat(listTpl, args); want != ListScriptRaceWithLsof(c.dir, c.before, c.after, c.lsof) {
			t.Fatalf("list script drifted for %+v", c)
		}
		args["gc"] = ""
		if want := rustFormat(listTpl, args); want != listScriptInner(c.dir, c.before, c.after, c.lsof, true) {
			t.Fatalf("keep list script drifted for %+v", c)
		}
		fargs := map[string]string{"d": shq(c.dir), "n": shq("a/b c.md"), "cap": fmt.Sprint(outbox.MaxBytes), "gap": c.before, "after_path_checks": c.after, "helpers": admin.FileIdentityHelpers(c.lsof), "dir_helpers": DirectoryIdentityHelpers()}
		if want := rustFormat(fileTpl, fargs); want != FileScriptRaceWithLsof(c.dir, "a/b c.md", c.before, c.after, c.lsof) {
			t.Fatalf("file script drifted for %+v", c)
		}
	}
	py, err := os.ReadFile("../../../../crates/am-base/src/outbox_delete_remote.py")
	if err != nil || string(py) != deleteRemotePy {
		t.Fatal("delete_remote.py drifted from crates/am-base/src/outbox_delete_remote.py")
	}
	if !strings.Contains(rustFn(t, src, "delete_command"), `"if command -v python3 >/dev/null 2>&1; then exec python3 -I -c {}; fi; printf 'unavailable\\n'"`) {
		t.Fatal("delete_command drifted")
	}
	if !strings.Contains(src, "pub const FILE_SLOTS: usize = 4;") || !strings.Contains(src, "LIST_TIMEOUT: Duration = Duration::from_secs(30)") || !strings.Contains(src, "FILE_IDLE_TIMEOUT: Duration = Duration::from_secs(60)") {
		t.Fatal("constants drifted")
	}
}
