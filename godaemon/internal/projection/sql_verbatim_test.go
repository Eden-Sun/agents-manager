package projection

import (
	"os"
	"strings"
	"testing"
)

func collapse(s string) string { return strings.Join(strings.Fields(s), " ") }

func TestProjectionSQLMatchesTheRustSourceVerbatim(t *testing.T) {
	raw, err := os.ReadFile("../../../daemon/src/projection.rs")
	if err != nil {
		t.Fatal(err)
	}
	rust := collapse(string(raw))
	for name, sql := range map[string]string{
		"sqlRecentlyRemovedBots": sqlRecentlyRemovedBots,
		"sqlUpsertProject":       sqlUpsertProject,
		"sqlUpsertBot":           sqlUpsertBot,
		"sqlEnsureConversation":  sqlEnsureConversation,
		"sqlRetireBot":           sqlRetireBot,
		"sqlRetireProject":       sqlRetireProject,
		"sqlVacateLocation":      sqlVacateLocation,
		"sqlVacateBotName":       sqlVacateBotName,
	} {
		if !strings.Contains(rust, `"`+collapse(sql)+`"`) {
			t.Errorf("%s is not verbatim in daemon/src/projection.rs:\n%s", name, collapse(sql))
		}
	}
	for _, constant := range []string{
		"const MAX_REMOVED_BOTS: usize = 1;",
		"const MAX_REMOVED_PROJECTS: usize = 3;",
		"const MAX_REMOVED_RATIO: f64 = 0.30;",
		`pub const ALLOW_BULK_ENV: &str = "AM_ALLOW_BULK_DELETE";`,
		"pub const REMOVAL_WINDOW_SECS: i64 = 60;",
	} {
		if !strings.Contains(rust, constant) {
			t.Errorf("gate constant drifted from projection.rs: %s", constant)
		}
	}
	if MaxRemovedBots != 1 || MaxRemovedProjects != 3 || MaxRemovedRatio != 0.30 || AllowBulkEnv != "AM_ALLOW_BULK_DELETE" || RemovalWindowSecs != 60 {
		t.Error("gate constants drifted")
	}
	base, err := os.ReadFile("../../../crates/am-base/src/db.rs")
	if err != nil {
		t.Fatal(err)
	}
	for _, order := range []string{"FROM bots WHERE deleted_at IS NULL ORDER BY position, created_at", "FROM projects WHERE deleted_at IS NULL ORDER BY position, created_at"} {
		if !strings.Contains(string(base), order) {
			t.Errorf("live row order drifted from am-base db.rs: %s", order)
		}
	}
}
