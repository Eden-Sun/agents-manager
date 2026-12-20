package config_test

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/sys/windows"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/localfs"
)

func makeJunction(t *testing.T, link, target string) {
	t.Helper()
	if out, err := exec.Command("cmd", "/c", "mklink", "/J", link, target).CombinedOutput(); err != nil {
		t.Fatalf("mklink /J %s %s: %v %s", link, target, err, out)
	}
}

func shortPathName(t *testing.T, p string) string {
	t.Helper()
	src, err := windows.UTF16PtrFromString(p)
	if err != nil {
		t.Fatal(err)
	}
	buf := make([]uint16, windows.MAX_LONG_PATH)
	n, err := windows.GetShortPathName(src, &buf[0], uint32(len(buf)))
	if err != nil {
		t.Fatalf("GetShortPathName %s: %v", p, err)
	}
	return windows.UTF16ToString(buf[:n])
}

func wantLivePathRefused(t *testing.T, name, p string) {
	t.Helper()
	if _, err := config.OpenShadowStore(context.Background(), p, localfs.New()); !errors.Is(err, config.ErrLivePath) {
		t.Errorf("%s %s: want ErrLivePath, got %v", name, p, err)
	}
}

func TestWindowsJunctionAndHardLinkToTheLiveConfigAreRefused(t *testing.T) {
	home := fakeHome(t)
	live := liveDir(home)
	link := filepath.Join(home, "junction")
	makeJunction(t, link, live)
	hard := filepath.Join(home, "hard.toml")
	if err := os.Link(filepath.Join(live, "config.toml"), hard); err != nil {
		t.Fatal(err)
	}
	wantLivePathRefused(t, "junction", filepath.Join(link, "config.toml"))
	wantLivePathRefused(t, "junction case variant", filepath.Join(link, "CONFIG.TOML"))
	wantLivePathRefused(t, "upper-case live dir", filepath.Join(strings.ToUpper(live), "config.toml"))
	wantLivePathRefused(t, "hard link", hard)
}

func TestWindowsShortNamesOfTheLiveConfigAreRefused(t *testing.T) {
	home := fakeHome(t)
	live := liveDir(home)
	file := filepath.Join(live, "config.toml")
	shortFile := shortPathName(t, file)
	shortDir := shortPathName(t, live)
	if strings.EqualFold(filepath.Base(shortFile), "config.toml") && strings.EqualFold(filepath.Base(shortDir), "agents-manager") {
		t.Skip("8.3 short-name generation is disabled on the volume holding the test temp dir, so no short alias of the live config exists")
	}
	wantLivePathRefused(t, "short file name", shortFile)
	wantLivePathRefused(t, "short dir name", filepath.Join(shortDir, "config.toml"))
	wantLivePathRefused(t, "short dir name case variant", filepath.Join(strings.ToLower(shortDir), "Config.toml"))
}

func TestWindowsShadowStoreRefusesToWriteOnceItsJunctionIsRepointedAtTheLiveDir(t *testing.T) {
	home := fakeHome(t)
	live := liveDir(home)
	before, err := os.ReadFile(filepath.Join(live, "config.toml"))
	if err != nil {
		t.Fatal(err)
	}
	other := t.TempDir()
	if err := os.WriteFile(filepath.Join(other, "config.toml"), []byte(seedText), 0o600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(home, "junction")
	makeJunction(t, link, other)
	s, err := config.OpenShadowStore(context.Background(), filepath.Join(link, "config.toml"), localfs.New())
	if err != nil {
		t.Fatalf("open through a junction to a non-live dir: %v", err)
	}
	if err := os.Remove(link); err != nil {
		t.Fatal(err)
	}
	makeJunction(t, link, live)
	if err := s.Update(context.Background(), setHerdr("repointed")); !errors.Is(err, config.ErrLivePath) {
		t.Fatalf("want ErrLivePath after the junction moved to the live dir, got %v", err)
	}
	after, err := os.ReadFile(filepath.Join(live, "config.toml"))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(before, after) {
		t.Fatalf("live config changed:\n%s", after)
	}
}
