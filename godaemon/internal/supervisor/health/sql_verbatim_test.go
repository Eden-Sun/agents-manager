package health

import (
	"context"
	"os"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
)

func collapseSpace(s string) string {
	return strings.Join(strings.Fields(s), " ")
}

func fromClause(sql string) string {
	i := strings.Index(sql, "FROM ")
	if i < 0 {
		return sql
	}
	return sql[i:]
}

func readRustSource(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return collapseSpace(string(b))
}

func TestIncidentAndProbeSQLMatchesTheRustStoreVerbatim(t *testing.T) {
	store := readRustSource(t, "../../../../crates/am-supervisor/src/supervisor/store.rs")
	roles := readRustSource(t, "../../../../crates/am-supervisor/src/supervisor/roles.rs")
	checks := map[string]string{
		"sqlInsertIncident":         sqlInsertIncident,
		"sqlRefreshIncident":        sqlRefreshIncident,
		"sqlResolveIncident":        sqlResolveIncident,
		"sqlSelectOpenIncident":     sqlSelectOpenIncident,
		"sqlOpenIncidents":          sqlOpenIncidents,
		"sqlIncidents":              sqlIncidents,
		"sqlAssignmentsIdleSince":   fromClause(sqlAssignmentsIdleSince),
		"sqlAssignmentsUndelivered": fromClause(sqlAssignmentsUndelivered),
		"sqlResponderUndelivered":   strings.ReplaceAll(fromClause(sqlResponderUndelivered), "%s", "{owner}"),
	}
	for name, sql := range checks {
		want := collapseSpace(strings.ReplaceAll(sql, "%s", "{}"))
		if !strings.Contains(store, want) {
			t.Errorf("%s is not verbatim in store.rs:\n%s", name, want)
		}
	}
	if !strings.Contains(roles, `pub const OWNER: &str = "COALESCE(claimed_by, role)";`) || ownerExpr != "COALESCE(claimed_by, role)" {
		t.Error("the owner expression drifted from roles.rs OWNER")
	}
	if !strings.Contains(store, "COALESCE({owner}, 'patrol')='patrol'") {
		t.Error("exhausted_inbox's owner filter drifted from store.rs")
	}
	if !strings.Contains(store, "pub const EXHAUSTED_SCAN_LIMIT: i64 = 20;") || exhaustedScanMax != 20 {
		t.Error("the exhausted scan limit drifted from store.rs")
	}
}

func TestSnapshotCountsLiveBotsAndSeverityFromTheSources(t *testing.T) {
	ctx := context.Background()
	s := healthShadowStore(t)
	seedBot(t, s, "a", "a", 1)
	seedBot(t, s, "b", "b", 0)
	seedRun(t, s, "run-a", "a", "running", "working", db.Now())
	src := SnapshotSources{Now: "", DataDir: t.TempDir(), DaemonConnected: true, Supervisor: map[string]any{"status": "idle"}}
	out, err := Snapshot(ctx, s, src)
	if err != nil {
		t.Fatal(err)
	}
	bots := out["bots"].(map[string]any)
	if bots["total"] != int64(2) || bots["running"] != int64(1) || bots["busy"] != int64(1) || bots["stopped"] != int64(1) {
		t.Fatalf("bots = %v", bots)
	}
	if out["status"] != "healthy" {
		t.Fatalf("status = %v", out["status"])
	}
}
