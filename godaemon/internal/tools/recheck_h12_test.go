package tools

import (
	"context"
	"reflect"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports/portstest"
)

func TestRecheckDiscardsTheResultWhenTheHostGenerationChangesDuringExecution(t *testing.T) {
	ctx := context.Background()
	auth := portstest.NewFakeHostAuthority(nil)
	auth.SetLive(LocalHost, 1)
	auth.SetHome(LocalHost, t.TempDir())
	current, err := auth.Fence(ctx, ports.HostID(LocalHost))
	if err != nil || current == nil {
		t.Fatalf("fence: %v", err)
	}
	exec := newScriptedExec(func(string) string {
		auth.SetLive(LocalHost, 2)
		return `{"loggedIn":true,"email":"fake@example.invalid"}`
	})
	d := localDeps(exec, auth, []Identity{{Name: "sample", Kind: "claude"}})
	seed := HostTools{Tools: map[string]ToolInfo{"claude": {Installed: true}}, Identities: map[string]IdentityInfo{"sample": UnknownIdentity("sample", "claude", SourceConfig, nil)}}
	if !d.Cache.Publish(ctx, auth, LocalHost, seed, *current) {
		t.Fatal("seed cache")
	}
	before, ok := d.Cache.Snapshot(LocalHost)
	if !ok {
		t.Fatal("missing seed")
	}
	out := RecheckIdentityLogin(ctx, d, LocalHost, "sample", *current)
	if out.LoggedIn != nil || out.Changed || out.ClearPrompt || out.NotifyLoggedIn || out.Unpark {
		t.Fatalf("stale result escaped: %+v", out)
	}
	after, ok := d.Cache.Snapshot(LocalHost)
	if !ok || !reflect.DeepEqual(before, after) {
		t.Fatalf("stale result wrote cache: before=%+v after=%+v", before, after)
	}
	if exec.ran("auth") != 1 {
		t.Fatalf("probe count = %d", exec.ran("auth"))
	}
}
