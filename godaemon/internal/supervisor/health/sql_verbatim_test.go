package health

import (
	"context"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
)

func fromClause(sql string) string {
	i := strings.Index(sql, "FROM ")
	if i < 0 {
		return sql
	}
	return sql[i:]
}

func TestIncidentProbeConstants(t *testing.T) {
	t.Parallel()
	if ownerExpr != "COALESCE(claimed_by, role)" {
		t.Fatal(ownerExpr)
	}
	if exhaustedScanMax != 20 {
		t.Fatal(exhaustedScanMax)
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
