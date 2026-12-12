package setup

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/muse"
)

func TestRemoteMuseStartKeepsOnlyTheCurrentAndPreviousRun(t *testing.T) {
	h := newHarness(t, museRunsSeed)
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	h.hosts.homes["box"] = home
	h.exec.handler = shellRun()
	ctx := t.Context()
	host, ok := h.hosts.Lookup(ctx, "box")
	if !ok {
		t.Fatal("remote fixture unavailable")
	}
	dir, err := h.remoteBotDir(ctx, host, "b")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(dir.Dir, muse.RunEnvDir), 0o700); err != nil {
		t.Fatal(err)
	}
	for _, run := range []string{"run-1", "run-2"} {
		writeMuseRunFiles(t, dir.Dir, run)
	}
	if _, err := h.installRemoteHook(ctx, host, testBot(muse.Kind), "", false, "run-3"); err != nil {
		t.Fatal(err)
	}
	if exists(t, filepath.Join(dir.Dir, "run-1-"+muse.HooksFile)) || exists(t, filepath.Join(dir.Dir, muse.RunEnvDir, "run-1")) {
		t.Fatal("remote run-1 start files survived the start of run-3")
	}
	if !exists(t, filepath.Join(dir.Dir, "run-2-"+muse.HooksFile)) || !exists(t, filepath.Join(dir.Dir, muse.RunEnvDir, "run-2")) {
		t.Fatal("remote run-2 (the previous run) lost its start files")
	}
	if !exists(t, filepath.Join(dir.Dir, "run-3-"+muse.HooksFile)) {
		t.Fatal("the current run's hooks file is missing")
	}
}
