package setup

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/muse"
)

const museRunsSeed = `INSERT INTO bots (id, project_id, name, kind, hook_token, created_at) VALUES ('b','p','n','muse','h','t');
INSERT INTO runs (id, bot_id, state, agent_status, started_at) VALUES
('run-alive','b','running','unknown','2026-01-01T00:00:00Z'),
('run-link','b','stopped','unknown','2026-01-01T00:00:01Z'),
('run-1','b','stopped','unknown','2026-01-01T00:00:02Z'),
('run-2','b','stopped','unknown','2026-01-01T00:00:03Z'),
('run-3','b','stopped','unknown','2026-01-01T00:00:04Z');
`

func writeMuseRunFiles(t *testing.T, botDir, run string) {
	t.Helper()
	envDir := filepath.Join(botDir, muse.RunEnvDir)
	if err := os.MkdirAll(envDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(botDir, run+"-"+muse.HooksFile), []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(envDir, run), []byte("AM_TOKEN=x\n"), 0o600); err != nil {
		t.Fatal(err)
	}
}

func museStart(t *testing.T, h *harness, run string) {
	t.Helper()
	if _, err := h.InjectedArgs(t.Context(), testBot(muse.Kind), localProject(), map[string]string{"AM_RUN_ID": run}); err != nil {
		t.Fatal(err)
	}
	writeMuseRunFiles(t, filepath.Join(h.Meta.DataDir(), "bots", "b"), run)
}

func exists(t *testing.T, path string) bool {
	t.Helper()
	_, err := os.Lstat(path)
	if err == nil {
		return true
	}
	if os.IsNotExist(err) {
		return false
	}
	t.Fatal(err)
	return false
}

func TestThreeMuseStartsKeepOnlyTheCurrentAndPreviousRun(t *testing.T) {
	h := newHarness(t, museRunsSeed)
	botDir := filepath.Join(h.Meta.DataDir(), "bots", "b")
	if err := os.MkdirAll(botDir, 0o700); err != nil {
		t.Fatal(err)
	}
	outside := filepath.Join(h.dir, "outside.txt")
	if err := os.WriteFile(outside, []byte("not ours"), 0o600); err != nil {
		t.Fatal(err)
	}
	unrelated := filepath.Join(botDir, "notes.txt")
	if err := os.WriteFile(unrelated, []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	writeMuseRunFiles(t, botDir, "run-alive")
	if err := os.Symlink(outside, filepath.Join(botDir, "run-link-"+muse.HooksFile)); err != nil {
		t.Fatal(err)
	}

	museStart(t, h, "run-1")
	museStart(t, h, "run-2")
	museStart(t, h, "run-3")

	for _, gone := range []string{"run-1"} {
		if exists(t, filepath.Join(botDir, gone+"-"+muse.HooksFile)) {
			t.Fatalf("%s hooks file survived the third start", gone)
		}
	}
	if exists(t, filepath.Join(botDir, muse.RunEnvDir, "run-1")) {
		t.Fatal("run-1 env file survived the third start")
	}
	for _, kept := range []string{"run-2", "run-3", "run-alive"} {
		if !exists(t, filepath.Join(botDir, kept+"-"+muse.HooksFile)) || !exists(t, filepath.Join(botDir, muse.RunEnvDir, kept)) {
			t.Fatalf("%s files were removed; only the current, previous and running runs may keep theirs", kept)
		}
	}
	if !exists(t, unrelated) {
		t.Fatal("an unrelated file in the bot directory was removed")
	}
	if !exists(t, filepath.Join(botDir, "run-link-"+muse.HooksFile)) {
		t.Fatal("a symlink was removed instead of being left alone")
	}
	raw, err := os.ReadFile(outside)
	if err != nil || string(raw) != "not ours" {
		t.Fatalf("the symlink target outside the bot directory changed: %q %v", raw, err)
	}
}
