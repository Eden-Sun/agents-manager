package main

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/api/buildslots"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

func liveHostCore(t *testing.T, config string, edit func(*core)) *core {
	t.Helper()
	opts := shadowOptions(t)
	opts.mode = ports.ModeLive
	if config != "" {
		path := filepath.Join(opts.dataDir, "config.toml")
		prev, err := os.ReadFile(path)
		if err != nil && !os.IsNotExist(err) {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, append(prev, []byte("\n"+config+"\n")...), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	c, err := newShadowCore(opts)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(c.closeShadowResources)
	t.Cleanup(releaseRouteRuntimes)
	t.Cleanup(buildslots.Reset)
	t.Setenv("HOME", t.TempDir())
	c.rt = newRuntimeSet(c)
	if edit != nil {
		edit(c)
	}
	if err := c.wireDomains(); err != nil {
		t.Fatal(err)
	}
	return c
}

func recoverStep(t *testing.T, c *core, name string) step {
	t.Helper()
	for _, s := range c.recover {
		if s.name == name {
			return s
		}
	}
	t.Fatalf("recover step %q is not registered", name)
	return step{}
}
