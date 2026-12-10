package store

import (
	"os"
	"strings"
	"testing"
)

func TestBotRequestSQLMatchesTheRustFileVerbatim(t *testing.T) {
	t.Parallel()
	src, err := os.ReadFile("../../../../crates/am-supervisor/src/supervisor/bot_requests.rs")
	if err != nil {
		t.Fatal(err)
	}
	rust := string(src)
	for name, sql := range map[string]string{
		"selectOpenRequestAt":   selectOpenRequestAt,
		"countQuietInboxEvent":  countQuietInboxEvent,
		"countQuietAssignment":  countQuietAssignment,
		"selectInboxByEventKey": selectInboxByEventKey,
		"selectInboxState":      selectInboxState,
		"updateInboxRoleWake":   updateInboxRoleWake,
	} {
		if !strings.Contains(rust, sql) {
			t.Errorf("%s is not verbatim in bot_requests.rs:\n%s", name, sql)
		}
	}
	if !strings.Contains(rust, "pub const DEDUPE_BUCKET_SECS") && !strings.Contains(rust, "const DEDUPE_BUCKET_SECS: i64 = 600;") {
		t.Error("dedupe window drifted from bot_requests.rs")
	}
}
