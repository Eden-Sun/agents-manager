//go:build unix

package hosts

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

func shRunner(t *testing.T, home string) (func(string) (string, error), *[]string) {
	t.Helper()
	var seen []string
	return func(script string) (string, error) {
		seen = append(seen, script)
		cmd := exec.Command("/bin/sh", "-c", script)
		cmd.Env = append(os.Environ(), "HOME="+home)
		out, err := cmd.Output()
		return string(out), err
	}, &seen
}

func TestRemoteMakeDirRunsTheScriptOnceAndParsesEachOutcome(t *testing.T) {
	home := t.TempDir()
	run, seen := shRunner(t, home)
	got, err := RemoteMakeDir(run, "~", "proj")
	want, _ := filepath.EvalSymlinks(home)
	if err != nil || got.Exists || got.Path != filepath.Join(want, "proj") {
		t.Fatalf("created = %+v err=%v", got, err)
	}
	if len(*seen) != 1 || (*seen)[0] != MakeDirScript("~", "proj") {
		t.Fatalf("must run exactly make_dir_script once: %q", *seen)
	}
	if got, err := RemoteMakeDir(run, "~", "proj"); err != nil || !got.Exists {
		t.Fatalf("second mkdir = %+v err=%v", got, err)
	}
	if err := os.MkdirAll(filepath.Join(home, ".ssh"), 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := RemoteMakeDir(run, "~/.ssh", "x"); err == nil || err.Error() != "forbidden directory" {
		t.Fatalf("credentials dir must be refused: %v", err)
	}
}

func TestRemoteListDirsParsesTheListingOfTheResolvedDirectory(t *testing.T) {
	home := t.TempDir()
	for _, d := range []string{"b", "a", ".hid"} {
		if err := os.Mkdir(filepath.Join(home, d), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	run, seen := shRunner(t, home)
	got, err := RemoteListDirs(run, "~", true, false)
	if err != nil {
		t.Fatal(err)
	}
	direct, perr := ParseDirListing(mustRun(t, run, DirListScript("~", true, false)), false)
	if perr != nil || len(got.Entries) != 2 || len(got.Entries) != len(direct.Entries) {
		t.Fatalf("listing = %+v direct = %+v err=%v", got, direct, perr)
	}
	if (*seen)[0] != DirListScript("~", true, false) {
		t.Fatalf("must run dir_list_script: %q", (*seen)[0])
	}
}

func TestRemoteDirHelpersPassTheTransportErrorThrough(t *testing.T) {
	boom := errors.New("ssh down")
	fail := func(string) (string, error) { return "", boom }
	if _, err := RemoteListDirs(fail, "", false, false); !errors.Is(err, boom) {
		t.Fatalf("list err = %v", err)
	}
	if _, err := RemoteMakeDir(fail, "~", "x"); !errors.Is(err, boom) {
		t.Fatalf("mkdir err = %v", err)
	}
}

func mustRun(t *testing.T, run func(string) (string, error), script string) string {
	t.Helper()
	out, err := run(script)
	if err != nil {
		t.Fatal(err)
	}
	return out
}
