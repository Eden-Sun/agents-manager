package main

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/appstate"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

func TestNewLiveCoreCreatesDefaultConfigOnFreshInstall(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	dir := filepath.Join(t.TempDir(), "fresh")
	opts := options{live: true, dataDir: dir, mode: ports.ModeLive, serveAPI: true, port: 45679, exe: "/test/agents-managerd-go", state: appstate.New("")}
	c, err := newLiveCore(opts)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.closeResources() })
	if _, err := os.Stat(config.PathIn(dir)); err != nil {
		t.Fatalf("default config not created: %v", err)
	}
	if c.opts.existingInstall {
		t.Error("fresh install marked as existing install")
	}
}
