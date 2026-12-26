package main

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/appstate"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

func freshOptions(t *testing.T, dir string) options {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	t.Setenv("AM_DATA_DIR", "")
	return options{live: true, dataDir: dir, mode: ports.ModeLive, serveAPI: true, port: 45679, exe: "/test/agents-managerd-go", state: appstate.New("")}
}

func wantMode(t *testing.T, path string, want os.FileMode) {
	t.Helper()
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if got := info.Mode().Perm(); runtime.GOOS != "windows" && got != want {
		t.Errorf("%s mode %o, want %o", path, got, want)
	}
}

func wantNoExternalAccess(t *testing.T, dir string) {
	t.Helper()
	cfg, err := config.Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Server.ExternalAccess == nil || *cfg.Server.ExternalAccess || !strings.HasPrefix(cfg.Server.Listen, "127.0.0.1:") {
		t.Fatalf("a fresh install must stay on loopback: listen=%q external_access=%v", cfg.Server.Listen, cfg.Server.ExternalAccess)
	}
}

func TestNewLiveCoreStartsAFreshInstall(t *testing.T) {
	for name, exists := range map[string]bool{"missing directory": false, "empty directory": true} {
		t.Run(name, func(t *testing.T) {
			base := filepath.Join(t.TempDir(), "parent")
			dir := filepath.Join(base, "fresh")
			if exists {
				if err := os.MkdirAll(dir, 0o700); err != nil {
					t.Fatal(err)
				}
			}
			for boot := 1; boot <= 2; boot++ {
				c, err := newLiveCore(freshOptions(t, dir))
				if err != nil {
					t.Fatal(err)
				}
				if boot == 1 && c.opts.existingInstall {
					t.Error("fresh install marked as existing install")
				}
				c.closeResources()
				wantNoExternalAccess(t, dir)
			}
			wantMode(t, base, 0o700)
			wantMode(t, dir, 0o700)
			wantMode(t, config.PathIn(dir), 0o600)
			wantMode(t, db.Path(dir), 0o600)
		})
	}
}

func TestNewLiveCoreRefusesAnExistingInstallWithoutItsConfig(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(db.Path(dir), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	_, err := newLiveCore(freshOptions(t, dir))
	if err == nil || !strings.Contains(err.Error(), "config.toml") || !strings.Contains(err.Error(), "拒絕啟動") {
		t.Fatalf("want a refusal that names the config, got %v", err)
	}
	if _, err := os.Lstat(config.PathIn(dir)); !os.IsNotExist(err) {
		t.Fatalf("a config was created for an existing install: %v", err)
	}
}

func TestNewLiveCoreRefusesADanglingConfigLink(t *testing.T) {
	dir := t.TempDir()
	if err := os.Symlink(filepath.Join(dir, "gone.toml"), config.PathIn(dir)); err != nil {
		t.Skip("no symlinks here:", err)
	}
	if _, err := newLiveCore(freshOptions(t, dir)); err == nil || !strings.Contains(err.Error(), "symlink") {
		t.Fatalf("want a refusal, got %v", err)
	}
	if info, err := os.Lstat(config.PathIn(dir)); err != nil || info.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("the link was replaced: %v %v", info, err)
	}
}
