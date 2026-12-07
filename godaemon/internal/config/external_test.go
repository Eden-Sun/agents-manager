package config

import (
	"os"
	"path/filepath"
	"testing"
)

func TestExternalAccessFlagFollowsTheFileAndFailsClosed(t *testing.T) {
	dir := t.TempDir()
	flag := NewExternalAccessFlag(dir)
	if flag.Enabled() {
		t.Fatal("missing config.toml must be off")
	}
	path := filepath.Join(dir, "config.toml")
	if err := os.WriteFile(path, []byte("[server]\nexternal_access = true\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if !flag.Enabled() {
		t.Fatal("external_access = true must be on")
	}
	if err := os.WriteFile(path, []byte("[server]\nexternal_access = false\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if flag.Enabled() {
		t.Fatal("external_access = false must be off after the file changes")
	}
	if err := os.WriteFile(path, []byte("[server\nbroken"), 0o600); err != nil {
		t.Fatal(err)
	}
	if flag.Enabled() {
		t.Fatal("unparsable config must fail closed")
	}
	if err := os.WriteFile(path, []byte("[agents]\nfleet_operators = []\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if flag.Enabled() {
		t.Fatal("config without external_access must be off")
	}
}
