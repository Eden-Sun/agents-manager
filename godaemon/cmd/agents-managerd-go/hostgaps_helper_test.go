package main

import (
	"os"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/api/buildslots"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
)

func liveHostCore(t *testing.T, extraConfig string, edit func(*core), optEdit ...func(*options)) *core {
	t.Helper()
	opts := liveFixture(t)
	if extraConfig != "" {
		path := config.PathIn(opts.dataDir)
		prev, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		body := strings.TrimPrefix(extraConfig, "[server]\n")
		if err := os.WriteFile(path, append(prev, []byte("\n"+body+"\n")...), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	opts.beforeWire = edit
	for _, fn := range optEdit {
		if fn != nil {
			fn(&opts)
		}
	}
	c, err := buildCoreForTest(t, opts)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(buildslots.Reset)
	t.Cleanup(func() { _ = c.shutdown(nil) })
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
