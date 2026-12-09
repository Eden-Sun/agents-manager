package transcript

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/localfs"
)

func TestLocalGrokHistoryRefusesWhatTheRustShellReads(t *testing.T) {
	dir := t.TempDir()
	home := filepath.Join(dir, "grok")
	real := filepath.Join(dir, "real-session")
	writeFile(t, filepath.Join(real, "chat_history.jsonl"), "LINKED")
	if err := os.MkdirAll(filepath.Join(home, "sessions", "%2Fa"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(real, filepath.Join(home, "sessions", "%2Fa", "sid-p")); err != nil {
		t.Fatal(err)
	}
	site := Site{Host: "local", Files: localfs.New(), Exec: fakeExec{}}
	ctx := context.Background()
	body, found, err := ReadHistory(ctx, site, home, "sid-p")
	if err != nil || !found || body != "" {
		t.Fatalf("local symlinked session dir: body=%q found=%v err=%v (Rust reads it; local is stricter)", body, found, err)
	}
	if err := os.Remove(filepath.Join(home, "sessions", "%2Fa", "sid-p")); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(home, "sessions", "%2Fa", "sid-p"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(filepath.Join(real, "chat_history.jsonl"), filepath.Join(home, "sessions", "%2Fa", "sid-p", "chat_history.jsonl")); err != nil {
		t.Fatal(err)
	}
	body, found, err = ReadHistory(ctx, site, home, "sid-p")
	if err != nil || !found || body != "" {
		t.Fatalf("local hardlinked chat_history: body=%q found=%v err=%v (Rust reads it; local is stricter)", body, found, err)
	}
}

func TestLocalRootWithTrailingSlashIsTheSameRoot(t *testing.T) {
	dir := t.TempDir()
	cfg := filepath.Join(dir, "cfg")
	cwrite(t, filepath.Join(cfg, "projects", "-cwd", claudeSID+".jsonl"), "SLASH")
	site := Site{Host: "local", Files: localfs.New()}
	for _, root := range []string{cfg, cfg + "/", cfg + "/."} {
		if _, body, ok, _ := ClaudeTail(context.Background(), site, []string{root}, claudeSID, ""); !ok || body != "SLASH" {
			t.Fatalf("root %q: %q %v", root, body, ok)
		}
	}
}
