package main

import (
	"encoding/json"
	"reflect"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/hostwire"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/tools"
)

func TestHostChangedShellIdentitiesSerializeLikeTheRustIdentity(t *testing.T) {
	t.Parallel()
	view := (&core{}).hostChangeViews(hostwire.HostChanges{}).Shell
	raw, err := json.Marshal(view([]tools.Identity{
		{Name: "cc2", Kind: "claude"},
		{Name: "co1", Kind: "codex", Host: "gpu", Env: map[string]string{"CODEX_HOME": "/h"}, Args: []string{"-x"}},
	}))
	if err != nil {
		t.Fatal(err)
	}
	var got []any
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatal(err)
	}
	want := []any{
		map[string]any{"name": "cc2", "kind": "claude", "env": map[string]any{}, "args": []any{}},
		map[string]any{"name": "co1", "kind": "codex", "host": "gpu", "env": map[string]any{"CODEX_HOME": "/h"}, "args": []any{"-x"}},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("host is left out when unset, env and args are never null: %s", raw)
	}
}
