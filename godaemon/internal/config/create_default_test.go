package config_test

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/localfs"
)

func TestCreateDefaultIfMissingCreatesOnce(t *testing.T) {
	path := filepath.Join(t.TempDir(), "sub", "config.toml")
	if err := config.CreateDefaultIfMissing(context.Background(), path, localfs.New()); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(path)
	if err != nil || len(raw) == 0 {
		t.Fatalf("created config: %v len=%d", err, len(raw))
	}
	cfg, err := config.Parse(raw)
	if err != nil {
		t.Fatalf("created config does not parse: %v", err)
	}
	if cfg.Server.ExternalAccess == nil || *cfg.Server.ExternalAccess {
		t.Fatalf("a new config must turn external access off explicitly:\n%s", raw)
	}
	custom := []byte("[server]\nlisten = '127.0.0.1:45678'\n")
	if err := os.WriteFile(path, custom, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := config.CreateDefaultIfMissing(context.Background(), path, localfs.New()); err != nil {
		t.Fatal(err)
	}
	again, _ := os.ReadFile(path)
	if string(again) != string(custom) {
		t.Fatalf("existing config overwritten:\n%s", again)
	}
}
