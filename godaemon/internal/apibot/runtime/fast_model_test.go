package runtime

import (
	"context"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/apibot/core"
)

func TestAFastOnOpus56BotPlansAStandardSpeedRequest(t *testing.T) {
	t.Parallel()
	for model, wantFast := range map[string]bool{"claude-opus-5-6": false, "claude-opus-5-5": true} {
		pr := newProdRig(t)
		pr.exec("UPDATE bots SET model='" + model + "', fast=1 WHERE id='b'")
		plan, err := pr.ports().Plan(context.Background(), key, false)
		if err != nil {
			t.Fatal(model, err)
		}
		provider, err := plan.NewProvider()
		if err != nil {
			t.Fatal(model, err)
		}
		request, err := provider.Encode(provider.Effort(), "system", []core.Message{{Role: "user", Content: "x"}}, nil)
		if err != nil {
			t.Fatal(model, err)
		}
		if got := request.Speed(); (got == "fast") != wantFast {
			t.Fatal(model, got)
		}
	}
}
