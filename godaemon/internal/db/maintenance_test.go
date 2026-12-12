package db

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/schemaguard"
)

func TestOpenMaintenanceRefusesAMissingFileAndCreatesNothing(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	if _, err := OpenMaintenance(dir); err == nil {
		t.Fatal("expected an error for a missing database")
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Fatalf("OpenMaintenance must not create files, dir now has %d entries", len(entries))
	}
}

func TestOpenMaintenanceRefusesAPathWithPercentSign(t *testing.T) {
	t.Parallel()
	dir := filepath.Join(t.TempDir(), "a%b")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(pinnedTemplatePath)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(Path(dir), b, 0o600); err != nil {
		t.Fatal(err)
	}
	_, err = OpenMaintenance(dir)
	if err == nil || !strings.Contains(err.Error(), "%") {
		t.Fatalf("expected a refusal for the %% path, got %v", err)
	}
}

func TestOpenMaintenanceRefusesAVersionMismatch(t *testing.T) {
	t.Parallel()
	dir := makeDataDir(t, schemaguard.PinnedVersion-1)
	_, err := OpenMaintenance(dir)
	if err == nil || !strings.Contains(err.Error(), "schema 版本") {
		t.Fatalf("expected a version refusal, got %v", err)
	}
}

func TestOpenMaintenanceIsOneWALConnectionWithABusyTimeout(t *testing.T) {
	t.Parallel()
	dir := makeDataDir(t, schemaguard.PinnedVersion)
	pool, err := OpenMaintenance(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { pool.Close() })
	if got := pool.Stats().MaxOpenConnections; got != 1 {
		t.Fatalf("MaxOpenConnections = %d, want 1", got)
	}
	var mode string
	if err := pool.QueryRowContext(context.Background(), "PRAGMA journal_mode").Scan(&mode); err != nil {
		t.Fatal(err)
	}
	if mode != "wal" {
		t.Fatalf("journal_mode = %q, want wal", mode)
	}
	var timeout int
	if err := pool.QueryRowContext(context.Background(), "PRAGMA busy_timeout").Scan(&timeout); err != nil {
		t.Fatal(err)
	}
	if timeout != 10000 {
		t.Fatalf("busy_timeout = %d, want 10000", timeout)
	}
}
