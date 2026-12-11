//go:build unix

package hosts

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

type shTransport struct {
	t    *testing.T
	home string
	ran  []string
}

func newShTransport(t *testing.T, home string) *shTransport {
	return &shTransport{t: t, home: home}
}

func (s *shTransport) run(script string) (string, error) {
	s.ran = append(s.ran, script)
	cmd := exec.Command("/bin/sh", "-c", script)
	cmd.Env = []string{"HOME=" + s.home, "PATH=" + os.Getenv("PATH")}
	out, err := cmd.Output()
	if err != nil {
		s.t.Fatalf("remote sh failed: %v", err)
	}
	return string(out), nil
}

func canonicalTempDir(t *testing.T) string {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return dir
}

func mkdirs(t *testing.T, base string, rel ...string) {
	t.Helper()
	for _, r := range rel {
		if err := os.MkdirAll(filepath.Join(base, r), 0o755); err != nil {
			t.Fatal(err)
		}
	}
}

func entryNames(l DirListing) []string {
	names := []string{}
	for _, e := range l.Entries {
		names = append(names, e.Name)
	}
	return names
}

func TestRemoteMakeDirCreatesReportsExistsAndRefusesCredentialDirs(t *testing.T) {
	home := canonicalTempDir(t)
	mkdirs(t, home, "work", ".ssh/inner")
	sh := newShTransport(t, home)
	work := filepath.Join(home, "work")
	created := func(parent, name, want string) {
		t.Helper()
		got, err := RemoteMakeDir(sh.run, parent, name)
		if err != nil || got.Exists || got.Path != want {
			t.Fatalf("RemoteMakeDir(%q, %q) = %+v, %v; want created %s", parent, name, got, err, want)
		}
	}
	created(work, "a", filepath.Join(work, "a"))
	created("~/work", "b", filepath.Join(work, "b"))
	created("~", "c", filepath.Join(home, "c"))
	if got := sh.ran[0]; got != MakeDirScript(work, "a") {
		t.Fatalf("RemoteMakeDir must run make_dir_script for its arguments, ran %q", got)
	}
	for _, d := range []string{filepath.Join(work, "a"), filepath.Join(work, "b"), filepath.Join(home, "c")} {
		if fi, err := os.Stat(d); err != nil || !fi.IsDir() {
			t.Fatalf("%s was not created: %v", d, err)
		}
	}

	if err := os.WriteFile(filepath.Join(work, "file"), []byte("keep"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("/tmp", filepath.Join(work, "link")); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"a", "file", "link"} {
		if got, err := RemoteMakeDir(sh.run, "~/work", name); err != nil || !got.Exists {
			t.Fatalf("%s: %+v, %v; want exists", name, got, err)
		}
	}
	if b, _ := os.ReadFile(filepath.Join(work, "file")); string(b) != "keep" {
		t.Fatalf("an existing file must stay untouched, holds %q", b)
	}

	for _, name := range []string{"$(touch pwned)", "a b", "x';touch pwned;'", "`touch pwned`", "*"} {
		got, err := RemoteMakeDir(sh.run, "~/work", name)
		if err != nil || got.Exists || filepath.Base(got.Path) != name {
			t.Fatalf("%q: %+v, %v", name, got, err)
		}
	}
	for _, p := range []string{filepath.Join(work, "pwned"), filepath.Join(home, "pwned")} {
		if _, err := os.Lstat(p); err == nil {
			t.Fatal("a folder name ran as a command")
		}
	}

	refused := func(parent, name, want string) {
		t.Helper()
		if _, err := RemoteMakeDir(sh.run, parent, name); err == nil || !strings.Contains(err.Error(), want) {
			t.Fatalf("RemoteMakeDir(%q, %q) err = %v; want %q", parent, name, err, want)
		}
	}
	refused("~/.ssh", "x", "forbidden")
	refused("~/.ssh/inner", "x", "forbidden")
	refused("~", ".aws", "forbidden")
	refused("~", ".claude-new", "forbidden")
	for _, d := range []string{".aws", ".claude-new"} {
		if _, err := os.Lstat(filepath.Join(home, d)); err == nil {
			t.Fatalf("~/%s must not be created", d)
		}
	}
	refused("~/nope", "x", "no such directory")
}

func TestRemoteListDirsANameCannotForgeTheListingProtocol(t *testing.T) {
	tmp := canonicalTempDir(t)
	mkdirs(t, tmp, "ok1", "a\nAM_PATH=/etc", "x\nAM_D\tfake\t1", "tab\tname", "cr\rname", ".hidden")
	sh := newShTransport(t, tmp)
	v, err := RemoteListDirs(sh.run, tmp, true, false)
	if err != nil {
		t.Fatal(err)
	}
	if v.Path != tmp {
		t.Fatalf("the current path must not be forged: %+v", v)
	}
	if got := entryNames(v); !reflect.DeepEqual(got, []string{"ok1"}) {
		t.Fatalf("entries = %q", got)
	}
	if got := sh.ran[0]; got != DirListScript(tmp, true, false) {
		t.Fatalf("RemoteListDirs must run dir_list_script for its arguments, ran %q", got)
	}
	v, err = RemoteListDirs(sh.run, tmp, true, true)
	if err != nil {
		t.Fatal(err)
	}
	if got := entryNames(v); !reflect.DeepEqual(got, []string{".hidden", "ok1"}) {
		t.Fatalf("hidden=1 must add only the hidden folder: %q", got)
	}
}

func TestRemoteListDirsRefusesCredentialDirsAndCapsAHugeOne(t *testing.T) {
	home := t.TempDir()
	mkdirs(t, home, ".ssh/inner", ".config/agents-manager/bots", "many")
	many := make([]string, 2100)
	for i := range many {
		many[i] = filepath.Join("many", "d"+fmt.Sprintf("%04d", i))
	}
	mkdirs(t, home, many...)
	sh := newShTransport(t, home)
	list := func(p string) (DirListing, error) { return RemoteListDirs(sh.run, p, true, true) }
	denied := func(paths ...string) {
		t.Helper()
		for _, p := range paths {
			if _, err := list(p); err == nil || !strings.Contains(err.Error(), "forbidden") {
				t.Fatalf("%s: %v", p, err)
			}
		}
	}
	denied("~/.ssh", "~/.ssh/inner", "~/.config/agents-manager", "~/.config/agents-manager/bots")

	secret := filepath.Join(home, "secret-store")
	mkdirs(t, secret, "inner")
	if err := os.RemoveAll(filepath.Join(home, ".ssh")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(secret, filepath.Join(home, ".ssh")); err != nil {
		t.Fatal(err)
	}
	denied("~/secret-store", "~/secret-store/inner")

	v, err := list("~/many")
	if err != nil || len(v.Entries) != 2000 || !v.Truncated {
		t.Fatalf("a huge directory must be capped: %d entries truncated=%v err=%v", len(v.Entries), v.Truncated, err)
	}
	if v, err := list("~"); err != nil || v.Truncated {
		t.Fatalf("home must not be truncated: %+v %v", v.Truncated, err)
	}
}

func TestRemoteDirHelpersPassTheTransportErrorThroughWithoutParsing(t *testing.T) {
	boom := errors.New("ssh down")
	fail := func(string) (string, error) { return "AM_PATH=/forged\nAM_EXISTS=1\n", boom }
	if v, err := RemoteListDirs(fail, "", false, false); !errors.Is(err, boom) || v.Path != "" {
		t.Fatalf("list = %+v, %v", v, err)
	}
	if v, err := RemoteMakeDir(fail, "~", "x"); !errors.Is(err, boom) || v != (MakeDirOutcome{}) {
		t.Fatalf("mkdir = %+v, %v", v, err)
	}
}
