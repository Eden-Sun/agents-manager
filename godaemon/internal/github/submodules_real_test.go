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

func TestListSubmodulesRunsGitScriptAgainstARealRepository(t *testing.T) {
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

	root := t.TempDir()
	repo := filepath.Join(root, "parent repo")
	checkout := filepath.Join(repo, "vendor", "checked out")
	for _, dir := range []string{checkout, filepath.Join(repo, "vendor", "missing")} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	git(repo, "init", "-q")
	git(repo, "remote", "add", "origin", "https://github.com/fixture-owner/parent.git")
	git(checkout, "init", "-q")
	git(checkout, "remote", "add", "origin", "https://github.com/fixture-owner/checked.git")
	if err := os.WriteFile(filepath.Join(repo, ".gitmodules"), []byte(`[submodule "missing"]
	path = vendor/missing
	url = https://github.com/fixture-owner/missing.git
[submodule "checked"]
	path = vendor/checked out
	url = https://github.com/fixture-owner/configured.git
`), 0o600); err != nil {
		t.Fatal(err)
	}

	e := newEnv(t)
	e.g.d.Exec = hostexec.New(hostexec.Config{LocalGeneration: 1})
	subs, err := e.g.ListSubmodules(t.Context(), db.Project{ID: "fixture", Host: LocalHost, Path: repo}, true)
	if err != nil {
		t.Fatal(err)
	}
	if len(subs) != 2 || subs[0].Path != "vendor/checked out" || subs[0].GitHub == nil ||
		subs[0].GitHub.URL != "https://github.com/fixture-owner/checked" ||
		subs[1].Path != "vendor/missing" || subs[1].GitHub != nil {
		t.Fatalf("submodules from real git: %+v", subs)
	}
}
