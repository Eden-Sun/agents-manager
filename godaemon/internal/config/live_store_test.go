package config_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/localfs"
)

func TestLiveStoreWritesTheLiveConfigKeepingCommentsAndManualEdits(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX layout and file modes: live config is %APPDATA%/agents-manager/config.toml on Windows")
	}
	home := fakeHome(t)
	live := filepath.Join(home, ".config", "agents-manager", "config.toml")
	if err := os.MkdirAll(filepath.Dir(live), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(live, []byte(seedText), 0o640); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(live, 0o640); err != nil {
		t.Fatal(err)
	}
	if _, err := config.OpenShadowStore(context.Background(), live, localfs.New()); !errors.Is(err, config.ErrLivePath) {
		t.Fatalf("the shadow opener must keep refusing the live file, got %v", err)
	}
	s, err := config.OpenLiveStore(context.Background(), live, localfs.New())
	if err != nil {
		t.Fatalf("open live: %v", err)
	}
	if err := s.Update(context.Background(), setHerdr("formal")); err != nil {
		t.Fatalf("update: %v", err)
	}
	raw, _ := os.ReadFile(live)
	for _, want := range []string{"# mine", "# keep", "# not ours", "formal"} {
		if !strings.Contains(string(raw), want) {
			t.Fatalf("%q lost from the live config:\n%s", want, raw)
		}
	}
	if info, err := os.Stat(live); err != nil || info.Mode().Perm() != 0o640 {
		t.Fatalf("the file mode must survive the rewrite: %v %v", info, err)
	}
}

func TestLiveStoreUndoRestoresTheLiveConfig(t *testing.T) {
	home := fakeHome(t)
	live := filepath.Join(home, ".config", "agents-manager", "config.toml")
	if err := os.MkdirAll(filepath.Dir(live), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(live, []byte(seedText), 0o600); err != nil {
		t.Fatal(err)
	}
	s, err := config.OpenLiveStore(context.Background(), live, localfs.New())
	if err != nil {
		t.Fatal(err)
	}
	change, err := s.Change(context.Background(), setHerdr("formal"))
	if err != nil {
		t.Fatalf("change: %v", err)
	}
	if err := s.Undo(context.Background(), change); err != nil {
		t.Fatalf("undo on the live store must not trip the live-path guard: %v", err)
	}
	if raw, _ := os.ReadFile(live); string(raw) != seedText {
		t.Fatalf("undo left %q", raw)
	}
}

func TestLiveStoreWritesThroughASymlinkedConfigWithoutReplacingTheLink(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "dotfiles", "config.toml")
	if err := os.MkdirAll(filepath.Dir(target), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(target, []byte(seedText), 0o600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, "config.toml")
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	s, err := config.OpenLiveStore(context.Background(), link, localfs.New())
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Update(context.Background(), setHerdr("formal")); err != nil {
		t.Fatal(err)
	}
	if info, err := os.Lstat(link); err != nil || info.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("the symlink was replaced by a regular file: %v %v", info, err)
	}
	if raw, _ := os.ReadFile(target); !strings.Contains(string(raw), "formal") || !strings.Contains(string(raw), "# mine") {
		t.Fatalf("the link's target did not get the edit: %q", raw)
	}
}
