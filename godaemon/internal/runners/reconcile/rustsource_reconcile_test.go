package reconcile

import (
	"strings"
	"testing"
)

func TestReconcileRunnerMatchesTheRustSourcesVerbatim(t *testing.T) {
	t.Parallel()
	src := readRustSource(t, "../../../../daemon/src/runners/reconcile.rs")
	for _, s := range []string{
		`"` + sqlRunsSince + `"`,
		"std::time::Duration::from_secs(15) };",
		"std::time::Duration::from_secs(5) };",
		`"host disconnected while starting bot"`,
		`"host gone"`,
		`"host is not connected"`,
		"if crate::config::is_api_kind(&bot.kind) { continue; }",
		"if bot.autostart != 1 ||",
	} {
		if !strings.Contains(src, collapseSpace(s)) {
			t.Errorf("runners/reconcile.rs drifted: %s", s)
		}
	}
	if deferredPassDelay.Seconds() != 15 || immediatePassGap.Seconds() != 5 {
		t.Error("pass timing drifted")
	}
	dbrs := readRustSource(t, "../../../../crates/am-base/src/db.rs")
	if !strings.Contains(dbrs, `"SELECT * FROM bots WHERE deleted_at IS NULL ORDER BY position, created_at"`) ||
		!strings.HasSuffix(sqlLiveBots, " FROM bots WHERE deleted_at IS NULL ORDER BY position, created_at") {
		t.Error("live_bots drifted from db.rs")
	}
}
