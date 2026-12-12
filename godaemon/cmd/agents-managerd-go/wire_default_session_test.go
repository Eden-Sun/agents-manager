package main

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/runwire"
)

func TestLiveAssemblyWiresDefaultSessionPeers(t *testing.T) {
	c, err := buildCoreForTest(t, liveFixture(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.shutdown(nil) })
	peers := c.lcRun.peers
	if peers.DefaultHerdr == nil || peers.DefaultHerdr() == nil {
		t.Fatal("default session herdr port is not wired in the production assembly")
	}
	if peers.CreateImportedBot == nil {
		t.Fatal("default session bot import is not wired in the production assembly")
	}
	err = c.lcRun.run.SyncDefault(context.Background())
	if err != nil && (errors.Is(err, runwire.ErrNotWired) || strings.Contains(err.Error(), "還沒接線")) {
		t.Fatalf("default session sync hit a missing wire: %v", err)
	}
}
