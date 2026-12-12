package tools

import (
	"context"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports/portstest"
)

func TestDropShellIdentityClaimsThePublishAndRemovesOnlyTheShellAlias(t *testing.T) {
	ctx := context.Background()
	auth := portstest.NewFakeHostAuthority(nil)
	auth.SetLive("h", 1)
	cache := NewCache()
	if _, known := cache.ShellIdentities("h"); known {
		t.Fatal("an unseen host has no shell snapshot")
	}
	seed, _ := auth.Fence(ctx, "h")
	cache.Publish(ctx, auth, "h", HostTools{
		Identities: map[string]IdentityInfo{
			"cc0": {Name: "cc0", Kind: "claude", Source: SourceShell},
			"cc1": {Name: "cc1", Kind: "claude", Source: SourceConfig},
			"cx0": {Name: "cx0", Kind: "codex", Source: SourceShell},
		},
		ShellIdentities: []Identity{{Name: "cc0", Kind: "claude"}, {Name: "cc0", Kind: "codex"}, {Name: "cc1", Kind: "claude"}},
	}, *seed)
	older, _ := auth.Fence(ctx, "h")
	newer, _ := auth.Fence(ctx, "h")
	if !cache.DropShellIdentity(ctx, auth, *newer, "h", "claude", "cc0") {
		t.Fatal("a fresh ticket publishes")
	}
	shell, known := cache.ShellIdentities("h")
	if !known || len(shell) != 2 || shell[0].Kind != "codex" || shell[1].Name != "cc1" {
		t.Fatalf("%v", shell)
	}
	snap, _ := cache.snapshot("h")
	if _, has := snap.Identities["cc0"]; has || len(snap.Identities) != 2 {
		t.Fatalf("%v", snap.Identities)
	}
	if cache.DropShellIdentity(ctx, auth, *older, "h", "claude", "cc1") {
		t.Fatal("an older ticket never publishes after a newer one")
	}
	last, _ := auth.Fence(ctx, "h")
	if !cache.DropShellIdentity(ctx, auth, *last, "h", "claude", "cc1") {
		t.Fatal("publish")
	}
	if snap, _ := cache.snapshot("h"); len(snap.ShellIdentities) != 1 || len(snap.Identities) != 2 {
		t.Fatal("a config-sourced identity stays in the status map")
	}
	shell[0].Name = "mutated"
	if again, _ := cache.ShellIdentities("h"); again[0].Name == "mutated" {
		t.Fatal("callers get a copy")
	}
}
