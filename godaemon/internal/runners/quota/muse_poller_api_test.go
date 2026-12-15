package quota

import (
	"context"
	"errors"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

func TestReadUsageTreatsAPIKeyReasonAsConfigured(t *testing.T) {
	d := MuseDeps{
		CLI: func(context.Context, string, *string, string) (string, error) {
			return `{"allowance":null,"reason":"api_key"}`, nil
		},
	}
	q, err := d.readUsage(context.Background(), "local", ports.HostFence{}, "muse", nil, nil)
	if q != nil {
		t.Fatalf("api_key usage must have no subscription quota, got %+v", q)
	}
	if !errors.Is(err, errMuseLoggedInNoUsage) {
		t.Fatalf("api_key usage must count as logged in with no usage data, got %v", err)
	}
}
