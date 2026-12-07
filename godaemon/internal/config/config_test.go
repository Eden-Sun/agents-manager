package config

import (
	"os"
	"path/filepath"
	"testing"
)

func TestLoadMissingFileIsEmptyConfig(t *testing.T) {
	if _, err := Load(t.TempDir()); err != nil {
		t.Fatalf("missing config.toml must not fail: %v", err)
	}
}

func TestLoadIgnoresUnknownFields(t *testing.T) {
	dir := t.TempDir()
	body := "[server]\nlisten = \"127.0.0.1:7788\"\nfuture_key = 1\n\n[unknown]\nx = true\n"
	if err := os.WriteFile(filepath.Join(dir, "config.toml"), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(dir); err != nil {
		t.Fatalf("unknown fields must be ignored: %v", err)
	}
}

func TestLoadRejectsInvalidToml(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "config.toml"), []byte("[broken\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(dir); err == nil {
		t.Fatal("invalid TOML must be an error")
	}
}
