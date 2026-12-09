package maint

import (
	"os"
	"slices"
	"strings"
	"testing"
)

func TestMaintenanceConstantsMatchTheRustSource(t *testing.T) {
	src, err := os.ReadFile("../../../../crates/am-supervisor/src/supervisor/maintenance.rs")
	if err != nil {
		t.Fatal(err)
	}
	rust := collapseSpace(string(src))
	for _, lit := range []string{
		`pub const RESOURCES: [&str; 2] = ["rebuild", "restart"];`,
		`pub const EXCLUSIVE: [&str; 1] = ["restart"];`,
		`pub const ESCALATE_AFTER_MINS: i64 = 5;`,
		`pub const ESCALATE_BEHIND_COMMITS: u64 = 3;`,
		`pub const ESCALATE_ENV: &str = "AM_MAINTENANCE_ESCALATE_MINS";`,
		`pub const DEFAULT_TTL_SECS: i64 = 900;`,
		`pub const MAX_TTL_SECS: i64 = 3600;`,
		`pub const RELEASED_REASON: &str = "lease released";`,
		`pub const FORCE_RELEASED_REASON: &str = "lease force-released";`,
		`pub const UNREADABLE_RETRY_SECS: i64 = 10;`,
	} {
		if !strings.Contains(rust, lit) {
			t.Errorf("maintenance.rs no longer has %q", lit)
		}
	}
	if !slices.Equal(Resources, []string{"rebuild", "restart"}) || !slices.Equal(Exclusive, []string{"restart"}) {
		t.Fatal("resource lists drifted")
	}
	if EscalateAfterMins != 5 || EscalateBehindCommits != 3 || EscalateEnv != "AM_MAINTENANCE_ESCALATE_MINS" ||
		DefaultTTLSecs != 900 || MaxTTLSecs != 3600 || ReleasedReason != "lease released" || ForceReleasedReason != "lease force-released" {
		t.Fatal("constants drifted from maintenance.rs")
	}
}
