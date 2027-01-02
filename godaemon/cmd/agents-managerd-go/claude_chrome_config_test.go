package main

import (
	"context"
	"errors"
	"slices"
	"testing"

	apicore "github.com/Eden-Sun/agents-manager/godaemon/internal/api/core"
)

func TestTheConfigWriterFlipsChromeInPlaceAndRefusesAStaleBotWrite(t *testing.T) {
	c := liveProjectsCore(t, "[server]\nlisten = '127.0.0.1:9'\n")
	w := apiConfigWriter{c}
	ctx := context.Background()
	if err := w.CreateProject(ctx, apicore.NewProjectCfg{ID: "p-live", Path: t.TempDir(), Label: "live", Host: "local"}); err != nil {
		t.Fatal(err)
	}
	if _, err := w.CreateBot(ctx, "p-live", apicore.NewBotCfg{ID: "b-live", Kind: "claude", Args: []string{"-x"},
		PickName: func(func(string) bool) (string, error) { return "live", nil }}); err != nil {
		t.Fatal(err)
	}
	args := func() []string {
		t.Helper()
		cfg, err := c.hosts.cfg.Get()
		if err != nil {
			t.Fatal(err)
		}
		return findProject(&cfg, "p-live").Bots[0].Args
	}
	flip := func(on bool) {
		t.Helper()
		if err := w.PatchBot(ctx, "b-live", apicore.BotPatch{ClaudeChrome: &on}); err != nil {
			t.Fatal(err)
		}
	}
	flip(true)
	if !slices.Equal(args(), []string{"--chrome", "-x"}) {
		t.Fatal(args())
	}
	flip(false)
	stale := []string{"--chrome", "-y"}
	if err := w.PatchBot(ctx, "b-live", apicore.BotPatch{Args: &stale, KeepChrome: true}); !errors.Is(err, apicore.ErrChromeUserOnly) {
		t.Fatal(err)
	}
	if !slices.Equal(args(), []string{"-x"}) {
		t.Fatal(args())
	}
}
