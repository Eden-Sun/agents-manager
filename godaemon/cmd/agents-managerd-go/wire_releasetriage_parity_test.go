package main

import (
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/triageledger"
)

func TestReleaseTriageWithoutAWiredModelIsQuietAndDoesNotReachOutside(t *testing.T) {
	c := shadowCore(t, nil)
	if err := wireReleaseTriage(c); err != nil {
		t.Fatal(err)
	}
	svc := c.triage.svc
	ctx := t.Context()
	const version = "1.0.0"
	if ok, err := triageledger.InsertVersion(ctx, c.store, "claude", version, []triageledger.Entry{{ID: "one", Bucket: "unmatched", Text: "Hook changed"}}); err != nil || !ok {
		t.Fatalf("insert = %v, %v", ok, err)
	}
	before := c.deny.Calls()
	if svc.ModelEnabled(ctx) || svc.AnalysisGap() != "release-triage model" {
		t.Fatalf("model enabled or incorrect ownership gap: %q", svc.AnalysisGap())
	}
	out, err := svc.RunAuto(ctx, "claude", []string{version}, nil)
	if err != nil {
		t.Fatal(err)
	}
	result := out["results"].([]any)[0].(map[string]any)
	row, err := triageledger.Get(ctx, c.store, "claude", version)
	if err != nil || row == nil || row.Status != "pending" || result["outcome"] != "fallback" || result["quiet"] != true || c.deny.Calls() != before {
		t.Fatalf("result = %v; row = %+v (%v); denied calls = %d", out, row, err, c.deny.Calls()-before)
	}
}
