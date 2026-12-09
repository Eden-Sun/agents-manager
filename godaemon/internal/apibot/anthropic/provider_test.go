package anthropic

import (
	"fmt"
	"log/slog"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/apibot/core"
)

func TestProviderNeverPrintsItsSettings(t *testing.T) {
	opts := core.DefaultOptions()
	opts.Model = "SENTINEL-ZZ-REDACT"
	opts.Effort = "SENTINEL-ZZ-REDACT"
	p := NewProvider(opts, nil, nil, nil)
	for _, got := range []string{fmt.Sprintf("%v", p), fmt.Sprintf("%+v", *p), fmt.Sprintf("%#v", *p), slog.AnyValue(*p).Resolve().String()} {
		if strings.Contains(got, "SENTINEL") {
			t.Fatalf("leaked: %s", got)
		}
	}
}

func TestProviderLowersEffortAndEncodesOnItsOwnEffort(t *testing.T) {
	p := NewProvider(core.DefaultOptions(), nil, nil, nil)
	if p.LowerEffort("high") != "medium" || p.LowerEffort("low") != "low" {
		t.Fatalf("%s %s", p.LowerEffort("high"), p.LowerEffort("low"))
	}
	req, err := p.Encode("low", "sys", []core.Message{{Role: "user", Content: "hi"}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	env, err := core.RequestEnvelopeOf(req)
	if err != nil || env.Options().Effort != "low" || p.Effort() != "high" {
		t.Fatalf("%v %v %s", env, err, p.Effort())
	}
}
