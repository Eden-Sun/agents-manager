package live_test

import (
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/live"
)

type fixedModels map[string]map[string]any

func (f fixedModels) Get(key string) (map[string]any, bool) {
	v, ok := f[key]
	return v, ok
}

func TestTheDefaultEffortComesFromTheFreshModelListOfTheBotsHostAndIdentity(t *testing.T) {
	list := map[string]any{"models": []any{
		map[string]any{"id": "gpt-6.1-sol", "default_effort": "Low"},
		map[string]any{"id": "gpt-6-luna", "default_effort": "medium"},
		map[string]any{"id": "gpt-6-astra", "default_effort": nil},
		map[string]any{"id": "gpt-7-test", "default_effort": "bogus"},
	}}
	empty := fixedModels{}
	if got := live.ModelDefaultEffort(empty, "local", "", "GPT-6.1-Sol", ""); got != "" {
		t.Fatalf("list not cached: got %q", got)
	}
	cached := fixedModels{"local/codex/": list}
	if got := live.ModelDefaultEffort(cached, "local", "", "GPT-6.1-Sol", ""); got != "low" {
		t.Fatalf("case-insensitive id: got %q", got)
	}
	if got := live.ModelDefaultEffort(cached, "local", "", "", "gpt-6-luna"); got != "medium" {
		t.Fatalf("unset bot model falls back to the run's model: got %q", got)
	}
	if got := live.ModelDefaultEffort(cached, "local", "", "", ""); got != "" {
		t.Fatalf("no model at all: got %q", got)
	}
	for _, model := range []string{"gpt-6-astra", "gpt-7-test", "gpt-9"} {
		if got := live.ModelDefaultEffort(cached, "local", "", "", model); got != "" {
			t.Fatalf("%s: no default or unknown level: got %q", model, got)
		}
	}
	if got := live.ModelDefaultEffort(cached, "local", "other", "GPT-6.1-Sol", ""); got != "" {
		t.Fatalf("another identity has its own list: got %q", got)
	}
}
