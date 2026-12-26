package maint

import (
	"slices"
	"testing"
)

func TestMaintenanceConstants(t *testing.T) {
	t.Parallel()
	if !slices.Equal(Resources, []string{"rebuild", "restart"}) || !slices.Equal(Exclusive, []string{"restart"}) {
		t.Fatal("resource lists drifted")
	}
	if EscalateAfterMins != 1 || EscalateBehindCommits != 3 || EscalateEnv != "AM_MAINTENANCE_ESCALATE_MINS" ||
		DefaultTTLSecs != 900 || MaxTTLSecs != 3600 || ReleasedReason != "lease released" || ForceReleasedReason != "lease force-released" {
		t.Fatal("constants drifted")
	}
}
