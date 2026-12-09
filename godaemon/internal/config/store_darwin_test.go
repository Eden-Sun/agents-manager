//go:build darwin

package config_test

import (
	"context"
	"errors"
	"path/filepath"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/localfs"
)

func TestDarwinCaseInsensitiveLiveNameIsRefused(t *testing.T) {
	home := fakeHome(t)
	variant := filepath.Join(home, ".config", "agents-manager", "CONFIG.TOML")
	if _, err := config.OpenShadowStore(context.Background(), variant, localfs.New()); !errors.Is(err, config.ErrLivePath) {
		t.Fatalf("want ErrLivePath for case variant, got %v", err)
	}
}
