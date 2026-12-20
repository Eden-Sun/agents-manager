package misc

import (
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
