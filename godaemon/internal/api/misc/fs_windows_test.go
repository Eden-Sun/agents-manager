package misc

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestWindowsBrowserKeepsPrivateDirectoriesOffLimits(t *testing.T) {
	home := t.TempDir()
	data := filepath.Join(home, "AppData", "Roaming", "agents-manager")
	for _, p := range []string{data, filepath.Join(data, "bots"), filepath.Join(home, ".ssh", "keys"), filepath.Join(home, ".claude-cc1", "projects")} {
		if !fsDirDenied(strings.ToUpper(p), home, data) {
			t.Errorf("accepted private directory %q", p)
		}
	}
	if fsDirDenied(data+"-other", home, data) {
		t.Fatal("rejected a sibling of the data directory")
	}
	path, err := canonicalize(home)
	if err != nil {
		t.Fatal(err)
	}
	if err := localMakeDir(path, "example"); err != nil {
		t.Fatal(err)
	}
	entries, _, err := localDirEntries(path, false)
	if err != nil || len(entries) != 1 || entries[0].Path != filepath.Join(path, "example") {
		t.Fatalf("entries = %+v, err = %v", entries, err)
	}
}

func TestWindowsBrowserSeesThroughJunctionsIntoPrivateDirectories(t *testing.T) {
	home := t.TempDir()
	data := filepath.Join(home, "AppData", "Roaming", "agents-manager")
	for _, d := range []string{filepath.Join(home, ".ssh", "keys"), filepath.Join(data, "bots")} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	outside := t.TempDir()
	for name, target := range map[string]string{"sshlink": filepath.Join(home, ".ssh"), "datalink": data} {
		if out, err := exec.Command("cmd", "/c", "mklink", "/J", filepath.Join(outside, name), target).CombinedOutput(); err != nil {
			t.Fatalf("mklink /J: %v %s", err, out)
		}
	}
	canonHome, err := canonicalize(home)
	if err != nil {
		t.Fatal(err)
	}
	canonData, err := canonicalize(data)
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{
		filepath.Join(outside, "sshlink"), filepath.Join(outside, "sshlink", "keys"),
		filepath.Join(outside, "datalink"), filepath.Join(outside, "datalink", "bots"),
	} {
		real, err := canonicalize(p)
		if err != nil {
			t.Fatal(err)
		}
		if strings.HasPrefix(strings.ToLower(real), strings.ToLower(outside)) {
			t.Fatalf("canonicalize(%q) = %q, junction was not resolved", p, real)
		}
		if !fsDirDenied(real, canonHome, canonData) {
			t.Errorf("accepted private directory reached through a junction: %q -> %q", p, real)
		}
	}
}
