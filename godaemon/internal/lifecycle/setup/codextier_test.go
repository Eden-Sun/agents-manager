package setup

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
)

func TestCodexProjectLayersClimbToTheGitRoot(t *testing.T) {
	h := newHarness(t, "")
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	sub := filepath.Join(root, "a", "b")
	if err := os.MkdirAll(filepath.Join(root, ".codex"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(sub, 0o700); err != nil {
		t.Fatal(err)
	}
	write(t, filepath.Join(root, ".codex", "config.toml"), "model_reasoning_effort = \"low\"\n", 0o600)
	project := localProject()
	project.Path = sub
	check := func(step string, want bool, chain ...string) {
		t.Helper()
		if _, effort := h.ProjectCodexOverrides(t.Context(), testBot("codex"), project, ""); effort != want {
			t.Error(step, effort)
		}
		out, err := exec.Command("sh", "-c", remoteCodexLayersScript(sub)).Output()
		if err != nil {
			t.Fatal(step, err)
		}
		same(t, step, string(out), strings.Join(chain, "\n")+"\nAM_LAYERS_END\n")
	}
	check("no marker", false, sub)
	write(t, filepath.Join(root, ".git"), "gitdir: elsewhere\n", 0o600)
	check("parent of the cwd", true, sub, filepath.Join(root, "a"), root)
	if err := os.Mkdir(filepath.Join(root, "a", ".git"), 0o700); err != nil {
		t.Fatal(err)
	}
	check("git folder without HEAD", true, sub, filepath.Join(root, "a"), root)
	write(t, filepath.Join(root, "a", ".git", "HEAD"), "ref: refs/heads/main\n", 0o600)
	check("nearer root", false, sub, filepath.Join(root, "a"))
	if _, effort := h.ProjectCodexOverrides(t.Context(), testBot("codex"), db.Project{Host: localHost, Path: root}, filepath.Join(root, ".codex")); effort {
		t.Error("CODEX_HOME counted as a project layer")
	}

	outside, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(root, "link")
	if err := os.Symlink(outside, link); err != nil {
		t.Fatal(err)
	}
	sub = link
	project.Path = link
	check("written path of a symlink", true, link, root, outside)
}
