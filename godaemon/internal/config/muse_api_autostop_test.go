package config

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

func loadMuseAPI(t *testing.T, body string) (Config, error) {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "config.toml"), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return Load(dir)
}

func TestMuseAPIAutoStopDefaults(t *testing.T) {
	cfg, err := loadMuseAPI(t, "[server]\nlisten = \"127.0.0.1:7788\"\n")
	if err != nil {
		t.Fatal(err)
	}
	if !cfg.MuseAPI.AutoStop {
		t.Fatal("auto_stop must default to true")
	}
	if cfg.MuseAPI.StopAt != ports.MuseAPIStopAtDefault {
		t.Fatalf("stop_at default = %q, want %q", cfg.MuseAPI.StopAt, ports.MuseAPIStopAtDefault)
	}
	p := cfg.MuseAPI.ToPort()
	if !p.AutoStop || p.StopAt != ports.MuseAPIStopAtDefault {
		t.Fatalf("port must carry defaults: %+v", p)
	}
}

func TestMuseAPIAutoStopExplicitOff(t *testing.T) {
	body := "[muse_api]\nenabled = true\nkey_file = \"~/k\"\nauto_stop = false\nstop_at = \"2027-01-01T00:00:00+08:00\"\n"
	cfg, err := loadMuseAPI(t, body)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.MuseAPI.AutoStop {
		t.Fatal("explicit auto_stop=false must stick")
	}
	if cfg.MuseAPI.StopAt != "2027-01-01T00:00:00+08:00" {
		t.Fatalf("stop_at = %q", cfg.MuseAPI.StopAt)
	}
}

func TestMuseAPIBadStopAtRejected(t *testing.T) {
	body := "[muse_api]\nauto_stop = true\nstop_at = \"tomorrow-ish\"\n"
	cfg, err := loadMuseAPI(t, body)
	if err != nil {
		t.Fatalf("bad stop_at must not fail the whole config load: %v", err)
	}
	if cfg.MuseAPI.StopAt != ports.MuseAPIStopAtDefault {
		t.Fatalf("bad stop_at must fall back to default, got %q", cfg.MuseAPI.StopAt)
	}
}

func TestMuseAPICountSinceParsesAndBadValueFallsBackToAllUsage(t *testing.T) {
	cfg, err := loadMuseAPI(t, "[muse_api]\nenabled = true\nkey_file = \"~/k\"\ncount_since = \"2026-12-17T08:30:00.123+08:00\"\n")
	if err != nil {
		t.Fatal(err)
	}
	if cfg.MuseAPI.CountSince != "2026-12-17T08:30:00.123+08:00" || cfg.MuseAPI.ToPort().CountSince != cfg.MuseAPI.CountSince {
		t.Fatalf("count_since = %+v", cfg.MuseAPI)
	}
	cfg, err = loadMuseAPI(t, "[muse_api]\nenabled = true\ncount_since = \"yesterday\"\n")
	if err != nil {
		t.Fatal(err)
	}
	if cfg.MuseAPI.CountSince != "" {
		t.Fatalf("invalid count_since must be cleared, got %q", cfg.MuseAPI.CountSince)
	}
}
