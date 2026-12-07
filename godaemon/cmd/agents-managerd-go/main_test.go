package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestRunRefusesRustPort(t *testing.T) {
	err := run([]string{"--port", "7788", "--data-dir", t.TempDir()})
	if err == nil || !strings.Contains(err.Error(), "reserved") {
		t.Fatalf("port 7788 must be refused, got %v", err)
	}
}

func TestDefaultPortAvoidsRustDaemon(t *testing.T) {
	if defaultPort != 7791 {
		t.Fatalf("defaultPort = %d, want 7791", defaultPort)
	}
}

func TestRunRejectsOutOfRangePort(t *testing.T) {
	for _, p := range []string{"0", "65536"} {
		if err := run([]string{"--port", p, "--data-dir", t.TempDir()}); err == nil {
			t.Fatalf("port %s must be rejected", p)
		}
	}
}

func TestRunRejectsInvalidConfig(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "config.toml"), []byte("[broken\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := run([]string{"--port", "7791", "--data-dir", dir}); err == nil {
		t.Fatal("invalid config.toml must abort startup")
	}
}
