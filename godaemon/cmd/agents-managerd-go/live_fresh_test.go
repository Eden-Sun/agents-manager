package main

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/appstate"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/extaccess"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/localfs"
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

const handWritten = "# my notes\n[server]\nlisten = \"127.0.0.1:45679\" # keep this port\nherdr_session = \"mine\"\n"

func writeConfig(t *testing.T, path, text string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
}

func bootAndDecide(t *testing.T, dir string) bool {
	t.Helper()
	c, err := newLiveCore(freshOptions(t, dir))
	if err != nil {
		t.Fatal(err)
	}
	defer c.closeResources()
	store, err := config.OpenLiveStore(context.Background(), config.PathIn(dir), localfs.New())
	if err != nil {
		t.Fatal(err)
	}
	on, err := extaccess.InitializeConfig(context.Background(), store, c.opts.existingInstall, false, c.opts.exe)
	if err != nil {
		t.Fatal(err)
	}
	return on
}

func TestAHandWrittenConfigStaysLocalAfterAFirstStartThatFailed(t *testing.T) {
	for _, linked := range []bool{false, true} {
		t.Run(map[bool]string{false: "regular", true: "symlink"}[linked], func(t *testing.T) {
			dir := t.TempDir()
			file := config.PathIn(dir)
			if linked {
				file = filepath.Join(t.TempDir(), "dotfiles.toml")
				if err := os.Symlink(file, config.PathIn(dir)); err != nil {
					t.Skip("no symlinks here:", err)
				}
			}
			writeConfig(t, file, handWritten)
			c, err := newLiveCore(freshOptions(t, dir))
			if err != nil {
				t.Fatal(err)
			}
			c.closeResources()
			wantNoExternalAccess(t, dir)
			raw, err := os.ReadFile(file)
			if err != nil {
				t.Fatal(err)
			}
			for _, keep := range []string{"# my notes", "listen = \"127.0.0.1:45679\" # keep this port", "herdr_session = \"mine\"", "external_access = false"} {
				if !strings.Contains(string(raw), keep) {
					t.Errorf("%q missing from the written file:\n%s", keep, raw)
				}
			}
			info, err := os.Lstat(config.PathIn(dir))
			if err != nil || (info.Mode()&os.ModeSymlink != 0) != linked {
				t.Errorf("config link not kept: %v %v", info, err)
			}
			if bootAndDecide(t, dir) {
				t.Error("the second start opened a new install to the network")
			}
		})
	}
}

func TestAnExplicitExternalAccessIsNeverRewritten(t *testing.T) {
	for _, want := range []bool{true, false} {
		dir := t.TempDir()
		text := handWritten + map[bool]string{true: "external_access = true\n", false: "external_access = false\n"}[want]
		writeConfig(t, config.PathIn(dir), text)
		for range 2 {
			if got := bootAndDecide(t, dir); got != want {
				t.Errorf("external access %v, want %v", got, want)
			}
		}
		if raw, err := os.ReadFile(config.PathIn(dir)); err != nil || string(raw) != text {
			t.Errorf("config changed: %v\n%s", err, raw)
		}
	}
}

func TestAnExistingInstallWithoutTheSettingIsDecidedAsBefore(t *testing.T) {
	for _, evidence := range []string{"database", "ui-token"} {
		t.Run(evidence, func(t *testing.T) {
			dir := t.TempDir()
			writeConfig(t, config.PathIn(dir), handWritten)
			path := db.Path(dir)
			if evidence == "ui-token" {
				path = filepath.Join(dir, "ui-token")
			}
			if err := os.WriteFile(path, nil, 0o600); err != nil {
				t.Fatal(err)
			}
			c, err := newLiveCore(freshOptions(t, dir))
			if err != nil {
				t.Fatal(err)
			}
			existing := c.opts.existingInstall
			c.closeResources()
			if raw, err := os.ReadFile(config.PathIn(dir)); err != nil || string(raw) != handWritten || !existing {
				t.Fatalf("existing=%v err=%v config:\n%s", existing, err, raw)
			}
			if !bootAndDecide(t, dir) {
				t.Error("an existing install must keep its network access")
			}
		})
	}
}

func TestAFreshInstallIsRefusedBeforeItsDatabaseWhenTheSettingCannotBeSaved(t *testing.T) {
	dir := t.TempDir()
	writeConfig(t, config.PathIn(dir), handWritten)
	if err := os.Mkdir(config.PathIn(dir)+".lock", 0o700); err != nil {
		t.Fatal(err)
	}
	if c, err := newLiveCore(freshOptions(t, dir)); err == nil {
		c.closeResources()
		t.Error("started without saving external_access = false")
	} else if !strings.Contains(err.Error(), "external_access") {
		t.Errorf("unclear refusal: %v", err)
	}
	if _, err := os.Lstat(db.Path(dir)); !os.IsNotExist(err) {
		t.Errorf("database created before the setting was saved: %v", err)
	}
}
