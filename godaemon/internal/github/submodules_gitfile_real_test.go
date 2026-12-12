package github

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/hostexec"
)

func TestListSubmodulesReadsAGitFileCheckoutAndStillRefusesTheUnchecked(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the local host execution port requires a Unix shell")
	}
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git is unavailable")
	}
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	git := func(dir string, args ...string) {
		t.Helper()
		cmd := exec.CommandContext(t.Context(), "git", append([]string{"-C", dir}, args...)...)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v: %s", args, err, out)
		}
	}

	repo := filepath.Join(t.TempDir(), "parent repo")
	gitfile := filepath.Join(repo, "vendor", "gitfile")
	if err := os.MkdirAll(filepath.Join(repo, "vendor", "unchecked"), 0o700); err != nil {
		t.Fatal(err)
	}
	git(repo, "init", "-q")
	git(repo, "remote", "add", "origin", "https://github.com/fixture-owner/parent.git")
	if err := os.MkdirAll(filepath.Dir(gitfile), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(repo, ".git", "modules"), 0o700); err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(t.Context(), "git", "init", "-q", "--separate-git-dir", filepath.Join(repo, ".git", "modules", "gitfile"), gitfile)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git init --separate-git-dir: %v: %s", err, out)
	}
	raw, err := os.ReadFile(filepath.Join(gitfile, ".git"))
	if err != nil || len(raw) == 0 {
		t.Fatalf("a checkout with a .git file was not created: %v", err)
	}
	if fi, err := os.Stat(filepath.Join(gitfile, ".git")); err != nil || fi.IsDir() {
		t.Fatalf("fixture .git must be a file for this case: %v", err)
	}
	git(gitfile, "remote", "add", "origin", "https://github.com/fixture-owner/gitfile.git")
	if err := os.WriteFile(filepath.Join(repo, ".gitmodules"), []byte(`[submodule "gitfile"]
	path = vendor/gitfile
	url = https://github.com/fixture-owner/gitfile.git
[submodule "unchecked"]
	path = vendor/unchecked
	url = https://github.com/fixture-owner/unchecked.git
`), 0o600); err != nil {
		t.Fatal(err)
	}

	e := newEnv(t)
	e.g.d.Exec = hostexec.New(hostexec.Config{LocalGeneration: 1})
	subs, lerr := e.g.ListSubmodules(t.Context(), db.Project{ID: "fixture", Host: LocalHost, Path: repo}, true)
	if lerr != nil {
		t.Fatal(lerr)
	}
	if len(subs) != 2 || subs[0].Path != "vendor/gitfile" || subs[0].GitHub == nil ||
		subs[0].GitHub.URL != "https://github.com/fixture-owner/gitfile" ||
		subs[1].Path != "vendor/unchecked" || subs[1].GitHub != nil {
		t.Fatalf("submodules from a git-file checkout and an unchecked directory: %+v", subs)
	}
}
