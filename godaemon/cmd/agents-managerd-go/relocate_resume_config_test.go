package main

import (
	"context"
	"path/filepath"
	"testing"

	apicore "github.com/Eden-Sun/agents-manager/godaemon/internal/api/core"
)

func TestResendingAMoveDoesNotRewriteInstructionPathsTwice(t *testing.T) {
	old := t.TempDir()
	nw := filepath.Join(old, "inner")
	c := liveProjectsCore(t, "[server]\nlisten = '127.0.0.1:9'\n\n[agents.projects]\np-live = ['"+old+"/AGENTS.md']\n")
	w := apiConfigWriter{c}
	ctx := context.Background()
	if err := w.CreateProject(ctx, apicore.NewProjectCfg{ID: "p-live", Path: old, Label: "live", Host: "local"}); err != nil {
		t.Fatal(err)
	}
	rel := &apicore.Relocation{Old: old, New: nw, Host: "local", Label: "live"}
	for range 2 {
		if err := w.PatchProject(ctx, "p-live", apicore.ProjectPatch{Relocate: rel}); err != nil {
			t.Fatal(err)
		}
	}
	cfg, err := c.hosts.cfg.Get()
	if err != nil {
		t.Fatal(err)
	}
	if got := cfg.Agents.Projects["p-live"]; len(got) != 1 || got[0] != nw+"/AGENTS.md" {
		t.Fatalf("instruction paths after a resent move: %v", got)
	}
	for range 2 {
		if err := w.RestoreProjectPath(ctx, "p-live", *rel); err != nil {
			t.Fatal(err)
		}
	}
	if cfg, err = c.hosts.cfg.Get(); err != nil {
		t.Fatal(err)
	}
	if got := cfg.Agents.Projects["p-live"]; len(got) != 1 || got[0] != old+"/AGENTS.md" {
		t.Fatalf("instruction paths after a repeated restore: %v", got)
	}
}
