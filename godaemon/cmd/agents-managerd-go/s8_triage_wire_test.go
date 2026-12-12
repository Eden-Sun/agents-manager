package main

import (
	"context"
	"testing"
)

func TestS8ShadowCoreWiresTriageWithoutAModelAndNamesTheGap(t *testing.T) {
	c := shadowCore(t, nil)
	if c.triage.svc == nil {
		t.Fatal("the triage service is not wired into the shadow core")
	}
	if c.triage.svc.ModelEnabled(context.Background()) {
		t.Fatal("a shadow core must not have a triage model that can call out")
	}
	if gap := c.triageGap(); gap == "" {
		t.Fatal("a shadow core must name the live ports that paid analysis needs, not run without them")
	}
}
