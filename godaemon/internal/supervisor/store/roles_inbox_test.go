package store

import (
	"os"
	"strings"
	"testing"
)

func TestRoleInboxSQLMatchesTheRustFilesVerbatim(t *testing.T) {
	roles := readRust(t, "roles.rs")
	storeRS := readRust(t, "store.rs")
	for name, frag := range map[string]string{
		"MarkDeliveredSQL": MarkDeliveredSQL,
		"requeueInboxSQL":  requeueInboxSQL,
		"ackInboxTemplate": ackInboxTemplate,
	} {
		if !strings.Contains(roles, frag) && !strings.Contains(storeRS, frag) {
			t.Errorf("%s is not verbatim in roles.rs or store.rs:\n%s", name, frag)
		}
	}
	for name, frag := range map[string]string{
		"due_for ORDER":     "ORDER BY created_at ASC, rowid ASC",
		"due_for cap":       "AND (notify_next_at IS NULL OR ",
		"list_for ORDER":    "ORDER BY {order} LIMIT ?",
		"list_for ordering": "\"created_at DESC, rowid DESC\"",
		"owner":             `pub const OWNER: &str = "COALESCE(claimed_by, role)";`,
	} {
		if !strings.Contains(roles, frag) {
			t.Errorf("%s drifted from roles.rs:\n%s", name, frag)
		}
	}
	for name, frag := range map[string]string{
		"compact body": compactHandledTemplate,
	} {
		if !strings.Contains(storeRS, strings.ReplaceAll(frag, "{ts}", "{ts}")) {
			t.Errorf("%s drifted from store.rs", name)
		}
	}
	if !strings.Contains(storeRS, "pub const COMPACT_HANDLED_AFTER_SECS: i64 = 24 * 3600;") || !strings.Contains(storeRS, "pub const COMPACT_HANDLED_MIN_BYTES: i64 = 16 * 1024;") {
		t.Error("compaction thresholds drifted from store.rs")
	}
}

func readRust(t *testing.T, name string) string {
	t.Helper()
	src, err := os.ReadFile("../../../../crates/am-supervisor/src/supervisor/" + name)
	if err != nil {
		t.Fatal(err)
	}
	return string(src)
}
