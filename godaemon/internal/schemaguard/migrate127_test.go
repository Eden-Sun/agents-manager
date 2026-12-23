package schemaguard

import (
	"context"
	"database/sql"
	"slices"
	"strings"
	"testing"
)

func queryPlan(t *testing.T, db *sql.DB, query string, args ...any) string {
	t.Helper()
	rows, err := db.Query("EXPLAIN QUERY PLAN "+query, args...)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var steps []string
	for rows.Next() {
		var id, parent, unused int
		var detail string
		if err := rows.Scan(&id, &parent, &unused, &detail); err != nil {
			t.Fatal(err)
		}
		steps = append(steps, detail)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return strings.Join(steps, " | ")
}

var plans127 = []struct{ name, query, before, after string }{
	{"latest run of a bot", "SELECT id FROM runs WHERE bot_id = 'b1' ORDER BY started_at DESC LIMIT 1",
		"SCAN runs | USE TEMP B-TREE FOR ORDER BY", "SEARCH runs USING INDEX runs_bot_started (bot_id=?)"},
	{"runs of a bot", "SELECT state FROM runs WHERE bot_id = 'b1'",
		"SCAN runs", "SEARCH runs USING INDEX runs_bot_started (bot_id=?)"},
	{"judge rows of a run", "SELECT COUNT(*) FROM judge_shadow WHERE run_id = 'r1' AND regex_verdict = 'stuck_queued' AND matched_line = 'x'",
		"SCAN judge_shadow", "SEARCH judge_shadow USING INDEX judge_shadow_run_verdict (run_id=? AND regex_verdict=?)"},
	{"uncleared limit hits of a bot", "SELECT id FROM judge_shadow WHERE bot_id = 'b1' AND cleared_at IS NULL AND regex_verdict = 'limit_hit' AND at >= '2026-01-01'",
		"SCAN judge_shadow", "SEARCH judge_shadow USING INDEX judge_shadow_bot_verdict_at (bot_id=? AND regex_verdict=? AND at>?)"},
	{"judge rows of an assignment", "SELECT COUNT(*) FROM judge_shadow WHERE assignment_id = 'a1' AND regex_verdict = 'report'",
		"SCAN judge_shadow", "SEARCH judge_shadow USING INDEX judge_shadow_assignment (assignment_id=?)"},
	{"judge rows since", "SELECT COUNT(*) FROM judge_shadow WHERE at >= '2026-01-01'",
		"SCAN judge_shadow", "SEARCH judge_shadow USING COVERING INDEX judge_shadow_at (at>?)"},
	{"newest judge rows", "SELECT id FROM judge_shadow ORDER BY at DESC LIMIT 5",
		"SCAN judge_shadow | USE TEMP B-TREE FOR ORDER BY", "SCAN judge_shadow USING INDEX judge_shadow_at"},
}

func TestMigrate127IndexesTheLookupsThatScannedRunsAndJudgeShadow(t *testing.T) {
	db, path := baseDB(t)
	seedV124Rows(t, db)
	if _, err := migrateWith(context.Background(), db, path, BaseVersion, Migrations[:126-BaseVersion]); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("INSERT INTO judge_shadow(id, at, bot_id, run_id, kind, matched_line, composer_idle, regex_verdict) VALUES ('j1','2026-01-01T00:00:08Z','b1','r1','claude','line',1,'limit_hit')"); err != nil {
		t.Fatal(err)
	}
	for _, p := range plans127 {
		if got := queryPlan(t, db, p.query); got != p.before {
			t.Fatalf("%s before 127: plan %q, want %q", p.name, got, p.before)
		}
	}
	tables := []string{"runs", "judge_shadow", "bots", "turns", "messages"}
	before := map[string][]string{}
	for _, table := range tables {
		before[table] = snapshotRows(t, db, table)
	}
	res, err := migrateWith(context.Background(), db, path, BaseVersion, Migrations[:127-BaseVersion])
	if err != nil {
		t.Fatal(err)
	}
	if res.From != 126 || res.To != 127 || versionOf(t, db) != 127 || !strings.HasSuffix(res.Backup, ".v126.bak") {
		t.Fatalf("res %+v version %d", res, versionOf(t, db))
	}
	for _, table := range tables {
		if after := snapshotRows(t, db, table); !slices.Equal(after, before[table]) {
			t.Fatalf("an index-only step must not change %s rows\nbefore %q\nafter %q", table, before[table], after)
		}
	}
	for _, p := range plans127 {
		if got := queryPlan(t, db, p.query); got != p.after {
			t.Fatalf("%s after 127: plan %q, want %q", p.name, got, p.after)
		}
	}
	again, err := migrateWith(context.Background(), db, path, BaseVersion, Migrations[:127-BaseVersion])
	if err != nil || again.Backup != "" || again.From != 127 || again.To != 127 {
		t.Fatalf("second run must be a no-op: %+v %v", again, err)
	}
	if _, err := Migrate(context.Background(), db, path); err != nil {
		t.Fatal(err)
	}
	if err := Check(context.Background(), db); err != nil {
		t.Fatalf("check after the remaining steps: %v", err)
	}
}

func TestFreshSchemaAnswersTheSameLookupsFromTheIndexes(t *testing.T) {
	db := freshDB(t)
	for _, p := range plans127 {
		if got := queryPlan(t, db, p.query); got != p.after {
			t.Fatalf("%s on a fresh database: plan %q, want %q", p.name, got, p.after)
		}
	}
}
