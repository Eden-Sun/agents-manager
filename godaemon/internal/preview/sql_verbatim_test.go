package preview

import (
	"os"
	"strings"
	"testing"
)

func collapseSpace(s string) string {
	return strings.Join(strings.Fields(s), " ")
}

func readRustSource(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return collapseSpace(string(b))
}

func TestPreviewSQLMatchesTheRustSourceVerbatim(t *testing.T) {
	preview := readRustSource(t, "../../../daemon/src/preview.rs")
	base := readRustSource(t, "../../../crates/am-base/src/db.rs")
	for name, sql := range map[string]string{
		"sqlRow":        sqlRow,
		"sqlLiveRows":   sqlLiveRows,
		"sqlStateMap":   sqlStateMap,
		"sqlPut":        sqlPut,
		"sqlPaneReused": sqlPaneReused,
	} {
		if want := collapseSpace(sql); !strings.Contains(preview, want) {
			t.Errorf("%s is not verbatim in preview.rs:\n%s", name, want)
		}
	}
	from := sqlLiveProjects[strings.Index(sqlLiveProjects, "FROM "):]
	if !strings.Contains(base, `"SELECT * `+from+`"`) {
		t.Errorf("sqlLiveProjects drifted from db::live_projects: %s", from)
	}
	if !strings.Contains(preview, collapseSpace(`const RESTRICTION_PENDING: &str = "`+strings.ReplaceAll(restrictionPending, "\n", `\n`)+`"`)) {
		t.Error("restrictionPending drifted from preview.rs")
	}
}
