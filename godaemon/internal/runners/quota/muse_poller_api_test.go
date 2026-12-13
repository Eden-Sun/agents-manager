package quota

import (
	"context"
	"testing"
)

func TestReadUsageTreatsAPIKeyReasonAsConfigured(t *testing.T) {
	d := MuseDeps{
		CLI: func(context.Context, string, *string, string) (string, error) {
			return `{"allowance":null,"reason":"api_key"}`, nil
		},
	}
	q, err := d.readUsage(context.Background(), "local", "muse", nil)
	if err != nil {
		t.Fatalf("api_key usage must not error: %v", err)
	}
	if q != nil {
		t.Fatalf("api_key usage must have no subscription quota, got %+v", q)
	}
}
