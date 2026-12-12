//go:build unix

package muse

import (
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func mustDo(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func put(t *testing.T, path, body string, mode fs.FileMode) {
	t.Helper()
	mustDo(t, os.MkdirAll(filepath.Dir(path), 0o700))
	mustDo(t, os.WriteFile(path, []byte(body), mode))
}

func shadowCmd(dir, real string, env ...string) *exec.Cmd {
	cmd := exec.Command("/bin/sh", "-c", ShadowSH([]ShadowDir{{Dir: dir, Real: real}}))
	cmd.Env = append(os.Environ(), env...)
	return cmd
}

func runShadow(t *testing.T, dir, real string) {
	t.Helper()
	if out, err := shadowCmd(dir, real).CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
}

func snapshot(t *testing.T, root string) string {
	t.Helper()
	var b strings.Builder
	mustDo(t, filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		body := ""
		switch {
		case d.Type()&fs.ModeSymlink != 0:
			body, err = os.Readlink(p)
		case d.Type().IsRegular():
			var raw []byte
			raw, err = os.ReadFile(p)
			body = string(raw)
		}
		b.WriteString(strings.TrimPrefix(p, root) + " " + info.Mode().String() + " " + body + "\n")
		return err
	}))
	return b.String()
}

func wantLink(t *testing.T, path, target string) {
	t.Helper()
	if got, err := os.Readlink(path); err != nil || got != target {
		t.Errorf("%s links to %q (%v), want %s", path, got, err, target)
	}
}

func wantFile(t *testing.T, path, body string) {
	t.Helper()
	if got, err := os.ReadFile(path); err != nil || string(got) != body {
		t.Errorf("%s = %q (%v), want %q", path, got, err, body)
	}
}

func absent(t *testing.T, path string) {
	t.Helper()
	if _, err := os.Lstat(path); err == nil {
		t.Errorf("%s must not exist", path)
	}
}

func TestTheShadowLinksEverythingButMuseAndNeverTouchesExistingFiles(t *testing.T) {
	real := filepath.Join(t.TempDir(), "it's real")
	dir := filepath.Join(real, "muse-m1")
	put(t, filepath.Join(real, "git/config"), "[user]\n", 0o600)
	put(t, filepath.Join(real, "muse/auth.json"), "default-account", 0o600)
	put(t, filepath.Join(real, "a b.toml"), "spaced", 0o600)
	put(t, filepath.Join(real, "theirs"), "real", 0o600)
	mustDo(t, os.MkdirAll(filepath.Join(real, ".hidden"), 0o700))
	mustDo(t, os.MkdirAll(filepath.Join(real, "gh"), 0o700))
	mustDo(t, os.Symlink("/nowhere/dangling", filepath.Join(real, "broken")))
	put(t, filepath.Join(dir, "gh/own"), "kept", 0o600)
	put(t, filepath.Join(dir, "theirs"), "mine", 0o600)
	before := snapshot(t, filepath.Join(real, "git"))
	runShadow(t, dir, real)
	first := snapshot(t, dir)
	runShadow(t, dir, real)
	if second := snapshot(t, dir); second != first {
		t.Errorf("a second run changed the directory:\n%s\nthen\n%s", first, second)
	}
	for _, name := range []string{"git", ".hidden", "a b.toml", "broken"} {
		wantLink(t, filepath.Join(dir, name), filepath.Join(real, name))
	}
	wantFile(t, filepath.Join(dir, "git/config"), "[user]\n")
	wantFile(t, filepath.Join(dir, "gh/own"), "kept")
	wantFile(t, filepath.Join(dir, "theirs"), "mine")
	wantFile(t, filepath.Join(real, "theirs"), "real")
	if st, err := os.Lstat(filepath.Join(dir, "muse")); err != nil || !st.IsDir() || st.Mode().Perm() != 0o700 {
		t.Errorf("muse must be the identity's own private directory: %v %v", st, err)
	}
	absent(t, filepath.Join(dir, "muse/auth.json"))
	absent(t, filepath.Join(dir, "muse-m1"))
	if after := snapshot(t, filepath.Join(real, "git")); after != before {
		t.Errorf("the real directory changed:\n%s\nthen\n%s", before, after)
	}
}

func TestARacingShadowNeverLinksInsideTheRealDirAndAFailedLinkIsAnError(t *testing.T) {
	tmp := t.TempDir()
	real, dir, bin := filepath.Join(tmp, "real"), filepath.Join(tmp, "id"), filepath.Join(tmp, "bin")
	mustDo(t, os.MkdirAll(filepath.Join(real, "git"), 0o700))
	put(t, filepath.Join(real, "gitconfig"), "x", 0o600)
	fakeLn := func(body string) { put(t, filepath.Join(bin, "ln"), "#!/bin/sh\n"+body+"\n", 0o700) }
	run := func() error { return shadowCmd(dir, real, "PATH="+bin+":"+os.Getenv("PATH")).Run() }
	fakeLn(`n=$#; eval "d=\${$n}"; eval "s=\${$((n-1))}"; /bin/ln -s "$s" "$d" 2>/dev/null; echo hit >> "` + tmp + `/raced"; exec /bin/ln "$@"`)
	if err := run(); err != nil {
		t.Errorf("the other side linking first is not a failure: %v", err)
	}
	wantFile(t, filepath.Join(tmp, "raced"), "hit\nhit\n")
	wantLink(t, filepath.Join(dir, "git"), filepath.Join(real, "git"))
	wantLink(t, filepath.Join(dir, "gitconfig"), filepath.Join(real, "gitconfig"))
	if inside, err := os.ReadDir(filepath.Join(real, "git")); err != nil || len(inside) != 0 {
		t.Errorf("something was created inside the real directory: %v %v", inside, err)
	}
	mustDo(t, os.RemoveAll(dir))
	fakeLn("exit 1")
	if run() == nil {
		t.Error("a link that cannot be created must exit non-zero")
	}
}

func TestConcurrentShadowsOfTheSameIdentityAgree(t *testing.T) {
	tmp := t.TempDir()
	real, dir := filepath.Join(tmp, "real"), filepath.Join(tmp, "id")
	names := strings.Split("a b c d e f g h i j", " ")
	for _, n := range names {
		mustDo(t, os.MkdirAll(filepath.Join(real, n), 0o700))
	}
	cmds := make([]*exec.Cmd, 6)
	for i := range cmds {
		cmds[i] = shadowCmd(dir, real)
		mustDo(t, cmds[i].Start())
	}
	for _, c := range cmds {
		if err := c.Wait(); err != nil {
			t.Errorf("a concurrent run failed: %v", err)
		}
	}
	for _, n := range names {
		wantLink(t, filepath.Join(dir, n), filepath.Join(real, n))
		if inside, err := os.ReadDir(filepath.Join(real, n)); err != nil || len(inside) != 0 {
			t.Errorf("real/%s gained %v (%v)", n, inside, err)
		}
	}
}

func TestSessionLogFollowsLinksAndSkipsDanglingOnes(t *testing.T) {
	dir := museDirWithLog(t, "2026/12/11", "x")
	mustDo(t, os.Symlink(filepath.Join(dir, "gone"), filepath.Join(dir, "sessions/2027")))
	mustDo(t, os.Symlink(filepath.Join(dir, "gone"), filepath.Join(dir, "sessions/2026/12/12")))
	want := filepath.Join(dir, "sessions/2026/12/11", session, "session.jsonl")
	if got, ok := SessionLog(dir, session); !ok || got != want {
		t.Errorf("%q %v, want %s", got, ok, want)
	}
	mustDo(t, os.Rename(filepath.Join(dir, "sessions/2026/12"), filepath.Join(dir, "moved")))
	mustDo(t, os.Symlink(filepath.Join(dir, "moved"), filepath.Join(dir, "sessions/2026/12")))
	if got, ok := SessionLog(dir, session); !ok || got != want {
		t.Errorf("a linked month was not followed: %q %v", got, ok)
	}
}
