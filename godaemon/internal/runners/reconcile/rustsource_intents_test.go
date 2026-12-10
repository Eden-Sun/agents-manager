package reconcile

import (
	"strings"
	"testing"
)

func TestRestartIntentRecoveryMatchesTheRustSourcesVerbatim(t *testing.T) {
	t.Parallel()
	src := readRustSource(t, "../../../../daemon/src/runners/restart_intents.rs")
	for _, s := range []string{
		`"` + sqlRunsAfterSource + `"`,
		"pub const ROTATION_INTENT_TTL_SECS: i64 = 15 * 60;",
		"const INTENT_SCHEMA: i64 = 1;",
		`"bot is gone"`,
		`"the stop never began"`,
		`format!("{why}（記失敗時出錯：{e:#}，已補記為 pending）")`,
		`format!("{why}（且記不下失敗：{e:#}；補記也失敗：{e2:#}）")`,
		`if in_progress > intents::MAX_ATTEMPTS {`,
	} {
		if !strings.Contains(src, collapseSpace(s)) {
			t.Errorf("restart_intents.rs drifted: %s", s)
		}
	}
	if RotationIntentTTLSecs != 15*60 || intentSchema != 1 {
		t.Error("intent constants drifted")
	}
	if !strings.Contains(readRustSource(t, "../../../../daemon/src/intents.rs"), "pub const MAX_ATTEMPTS: i64 = 5;") || MaxIntentAttempts != 5 {
		t.Error("MAX_ATTEMPTS drifted")
	}
	if !strings.Contains(readRustSource(t, "../../../../daemon/src/reconcile.rs"), "const SECS: [u64; 5] = [2, 5, 15, 30, 60];") {
		t.Error("recovery_retry_delay drifted")
	}
}
