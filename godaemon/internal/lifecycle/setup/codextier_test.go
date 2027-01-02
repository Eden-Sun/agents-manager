package setup

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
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
		same(t, step, string(out), "AM_LAYERS_BEGIN\n"+strings.Join(chain, "\n")+"\nAM_LAYERS_END\n")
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

type hangingExec struct{ *scriptExec }

func (hangingExec) Exec(ctx context.Context, _ ports.HostFence, _ string, _ []byte) (ports.ExecResult, error) {
	<-ctx.Done()
	return ports.ExecResult{}, ctx.Err()
}

func TestRemoteCodexLayerCheckFailuresFallBackToArgv(t *testing.T) {
	good := "AM_LAYERS_BEGIN\n/repo\nAM_LAYERS_END\n"
	run := func(layers ports.ExecResult, err error) (bool, bool) {
		h := newHarness(t, "")
		h.exec.handler = func(_, cmd string, stdin []byte) (ports.ExecResult, error) {
			if strings.Contains(cmd+string(stdin), "AM_LAYERS_BEGIN") {
				return layers, err
			}
			return ports.ExecResult{Stdout: "AM_PROFILE_MISSING\n"}, nil
		}
		return h.ProjectCodexOverrides(t.Context(), testBot("codex"), boxProject(), "/home/remote/.codex")
	}
	if tier, effort := run(ports.ExecResult{Stdout: good}, nil); tier || effort {
		t.Fatal("a clean reply must keep the profile", tier, effort)
	}
	bad := map[string]ports.ExecResult{
		"exit code":      {Stdout: good, ExitCode: 1},
		"truncated":      {Stdout: good, StdoutTruncated: true},
		"empty":          {},
		"no begin":       {Stdout: "/repo\nAM_LAYERS_END\n"},
		"banner":         {Stdout: "welcome" + good},
		"no end":         {Stdout: "AM_LAYERS_BEGIN\n/repo\n"},
		"no folders":     {Stdout: "AM_LAYERS_BEGIN\nAM_LAYERS_END\n"},
		"relative line":  {Stdout: "AM_LAYERS_BEGIN\n/repo\nnoise\nAM_LAYERS_END\n"},
		"trailing noise": {Stdout: good + "bye\n"},
	}
	for name, reply := range bad {
		if tier, effort := run(reply, nil); !tier || !effort {
			t.Error(name, tier, effort)
		}
	}
	if tier, effort := run(ports.ExecResult{}, errors.New("ssh down")); !tier || !effort {
		t.Error("transport error", tier, effort)
	}

	old := codexLayersBudget
	codexLayersBudget = 50 * time.Millisecond
	t.Cleanup(func() { codexLayersBudget = old })
	h := newHarness(t, "")
	h.Exec = hangingExec{h.exec}
	if tier, effort := h.ProjectCodexOverrides(t.Context(), testBot("codex"), boxProject(), ""); !tier || !effort {
		t.Error("hang", tier, effort)
	}
	if t.Context().Err() != nil {
		t.Error("the caller's context must survive the check")
	}
}
