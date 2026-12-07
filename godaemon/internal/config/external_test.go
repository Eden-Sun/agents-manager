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

func TestExternalAccessFlagRereadsAfterTheFileDisappears(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.toml")
	on := []byte("[server]\nexternal_access = true\n")
	if err := os.WriteFile(path, on, 0o600); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	flag := NewExternalAccessFlag(dir)
	if !flag.Enabled() {
		t.Fatal("precondition: external_access = true must be on")
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if flag.Enabled() {
		t.Fatal("a missing config.toml must be off")
	}
	changed := []byte("[server]\nexternal_access = fals\n")
	if len(changed) != len(on) {
		t.Fatal("test data must keep the same size to reuse the stamp")
	}
	if err := os.WriteFile(path, changed, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(path, info.ModTime(), info.ModTime()); err != nil {
		t.Fatal(err)
	}
	if flag.Enabled() {
		t.Fatal("after the file reappears with the old stamp, the cached on-value must not be reused")
	}
}
