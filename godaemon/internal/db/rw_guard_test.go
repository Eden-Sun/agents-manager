package db

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"regexp"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/schemaguard"
)

func setupRaw(t *testing.T, dir string, stmts ...string) {
	t.Helper()
	db, err := sql.Open("sqlite", "file:"+Path(dir)+"?_pragma=busy_timeout(10000)&_pragma=foreign_keys(1)&_pragma=journal_mode(WAL)")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	for _, s := range stmts {
		if _, err := db.Exec(s); err != nil {
			t.Fatalf("setup %q: %v", s, err)
		}
	}
}

func withForbidden(t *testing.T, names ...string) {
	t.Helper()
	prev := map[string]*bool{}
	for _, n := range names {
		if v, ok := forbiddenWriteTables[n]; ok {
			vv := v
			prev[n] = &vv
		} else {
			prev[n] = nil
		}
		forbiddenWriteTables[n] = true
	}
	t.Cleanup(func() {
		for n, v := range prev {
			if v == nil {
				delete(forbiddenWriteTables, n)
			} else {
				forbiddenWriteTables[n] = *v
			}
		}
	})
}

func guardSchema(t *testing.T, dir string) {
	t.Helper()
	setupRaw(t, dir,
		"CREATE TABLE guard_parent (id TEXT PRIMARY KEY)",
		"CREATE TABLE guard_cascade (id TEXT PRIMARY KEY, parent_id TEXT REFERENCES guard_parent(id) ON DELETE CASCADE)",
		"CREATE TABLE guard_setnull (id TEXT PRIMARY KEY, parent_id TEXT REFERENCES guard_parent(id) ON DELETE SET NULL)",
		"CREATE TABLE guard_upsert (id TEXT PRIMARY KEY, v TEXT NOT NULL)",
		"CREATE TABLE guard_src (id TEXT PRIMARY KEY)",
		"CREATE TABLE guard_sink (id TEXT PRIMARY KEY)",
		"CREATE TRIGGER guard_src_fires AFTER INSERT ON guard_src BEGIN INSERT INTO guard_sink (id) VALUES (NEW.id); END",
		"INSERT INTO guard_parent (id) VALUES ('p1')",
		"INSERT INTO guard_cascade (id, parent_id) VALUES ('c1', 'p1')",
		"INSERT INTO guard_setnull (id, parent_id) VALUES ('s1', 'p1')",
		"INSERT INTO guard_upsert (id, v) VALUES ('u1', 'old')",
	)
}

func rowCount(t *testing.T, rw *sql.DB, query string, args ...any) int {
	t.Helper()
	var n int
	if err := rw.QueryRow(query, args...).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestGuardRefusesUpsertIntoAForbiddenTable(t *testing.T) {
	dir := makeDataDir(t, schemaguard.PinnedVersion)
	guardSchema(t, dir)
	withForbidden(t, "guard_upsert")
	rw := openRWForTest(t, dir)
	_, err := rw.Exec("INSERT INTO guard_upsert (id, v) VALUES ('u1', 'new') ON CONFLICT(id) DO UPDATE SET v = excluded.v")
	if err == nil || !strings.Contains(err.Error(), "not authorized") {
		t.Fatalf("UPSERT into a forbidden table was not refused: %v", err)
	}
	var v string
	if err := rw.QueryRow("SELECT v FROM guard_upsert WHERE id = 'u1'").Scan(&v); err != nil || v != "old" {
		t.Fatalf("row changed after refused UPSERT: v=%q err=%v", v, err)
	}
}

func TestGuardRefusesReplaceIntoAForbiddenTable(t *testing.T) {
	dir := makeDataDir(t, schemaguard.PinnedVersion)
	guardSchema(t, dir)
	withForbidden(t, "guard_upsert")
	rw := openRWForTest(t, dir)
	_, err := rw.Exec("INSERT OR REPLACE INTO guard_upsert (id, v) VALUES ('u1', 'new')")
	if err == nil || !strings.Contains(err.Error(), "not authorized") {
		t.Fatalf("REPLACE into a forbidden table was not refused: %v", err)
	}
	var v string
	if err := rw.QueryRow("SELECT v FROM guard_upsert WHERE id = 'u1'").Scan(&v); err != nil || v != "old" {
		t.Fatalf("row changed after refused REPLACE: v=%q err=%v", v, err)
	}
}

func TestGuardRefusesAWriteFromATriggerOnAnAllowedTable(t *testing.T) {
	dir := makeDataDir(t, schemaguard.PinnedVersion)
	guardSchema(t, dir)
	withForbidden(t, "guard_sink")
	rw := openRWForTest(t, dir)
	_, err := rw.Exec("INSERT INTO guard_src (id) VALUES ('x')")
	if err == nil || !strings.Contains(err.Error(), "not authorized") {
		t.Fatalf("trigger write into a forbidden table was not refused: %v", err)
	}
	if n := rowCount(t, rw, "SELECT count(*) FROM guard_src"); n != 0 {
		t.Fatalf("the allowed insert must roll back with the refused trigger, guard_src has %d rows", n)
	}
}

func TestGuardRefusesCascadeAndSetNullIntoForbiddenChildren(t *testing.T) {
	for _, child := range []string{"guard_cascade", "guard_setnull"} {
		dir := makeDataDir(t, schemaguard.PinnedVersion)
		guardSchema(t, dir)
		withForbidden(t, child)
		rw := openRWForTest(t, dir)
		_, err := rw.Exec("DELETE FROM guard_parent WHERE id = 'p1'")
		if err == nil || !strings.Contains(err.Error(), "not authorized") {
			t.Fatalf("%s: delete of an allowed parent reached a forbidden child: %v", child, err)
		}
		if n := rowCount(t, rw, "SELECT count(*) FROM guard_parent"); n != 1 {
			t.Fatalf("%s: parent row must survive the refused delete, count=%d", child, n)
		}
		if n := rowCount(t, rw, "SELECT count(*) FROM "+child+" WHERE parent_id = 'p1'"); n != 1 {
			t.Fatalf("%s: forbidden child changed, count=%d", child, n)
		}
	}
}

func TestGuardControlTheCascadeFiresWhenTheChildIsAllowed(t *testing.T) {
	t.Parallel()
	dir := makeDataDir(t, schemaguard.PinnedVersion)
	guardSchema(t, dir)
	rw := openRWForTest(t, dir)
	if _, err := rw.Exec("DELETE FROM guard_parent WHERE id = 'p1'"); err != nil {
		t.Fatalf("control delete: %v", err)
	}
	if n := rowCount(t, rw, "SELECT count(*) FROM guard_cascade"); n != 0 {
		t.Fatalf("CASCADE did not fire, guard_cascade has %d rows", n)
	}
	if n := rowCount(t, rw, "SELECT count(*) FROM guard_setnull WHERE parent_id IS NULL"); n != 1 {
		t.Fatalf("SET NULL did not fire, nulled rows=%d", n)
	}
}

func TestSQLiteCodeReturnsThePrimaryCodeAndKeepsTheExtendedOne(t *testing.T) {
	t.Parallel()
	dir := makeDataDir(t, schemaguard.PinnedVersion)
	rw := openRWForTest(t, dir)
	ctx := context.Background()
	if _, err := rw.ExecContext(ctx, "INSERT INTO quota_cache (key, quota_json, updated_at) VALUES ('dup', '{}', 't')"); err != nil {
		t.Fatal(err)
	}
	_, err := rw.ExecContext(ctx, "INSERT INTO quota_cache (key, quota_json, updated_at) VALUES ('dup', '{}', 't')")
	if SQLiteExtendedCode(err) != 1555 {
		t.Fatalf("extended code = %d, want 1555 (CONSTRAINT_PRIMARYKEY): %v", SQLiteExtendedCode(err), err)
	}
	if got := SQLiteCode(err); got != SQLiteConstraint {
		t.Fatalf("primary code = %d, want %d", got, SQLiteConstraint)
	}
}

var writeVerbRE = regexp.MustCompile(`(?i)\b(?:insert\s+(?:or\s+\w+\s+)?into|replace\s+into|update(?:\s+or\s+\w+)?|delete\s+from)\s+"?([A-Za-z_][A-Za-z0-9_]*)"?`)

type writeEdge struct {
	from, to, via string
}

func schemaWriteHoles(db *sql.DB, forbidden map[string]bool) ([]string, error) {
	ctx := context.Background()
	tables, err := queryStrings(ctx, db, "SELECT name FROM sqlite_master WHERE type = 'table' AND name NOT LIKE 'sqlite_%' ORDER BY name")
	if err != nil {
		return nil, err
	}
	var edges []writeEdge
	for _, tbl := range tables {
		rows, err := db.QueryContext(ctx, fmt.Sprintf("PRAGMA foreign_key_list(%q)", tbl))
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var id, seq int
			var parent, from string
			var to, onUpdate, onDelete, match sql.NullString
			if err := rows.Scan(&id, &seq, &parent, &from, &to, &onUpdate, &onDelete, &match); err != nil {
				rows.Close()
				return nil, err
			}
			for _, action := range []string{onUpdate.String, onDelete.String} {
				switch strings.ToUpper(action) {
				case "CASCADE", "SET NULL", "SET DEFAULT":
					edges = append(edges, writeEdge{from: parent, to: tbl, via: "FK " + action})
				}
			}
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return nil, err
		}
		rows.Close()
	}
	trig, err := db.QueryContext(ctx, "SELECT tbl_name, sql FROM sqlite_master WHERE type = 'trigger'")
	if err != nil {
		return nil, err
	}
	for trig.Next() {
		var host string
		var body sql.NullString
		if err := trig.Scan(&host, &body); err != nil {
			trig.Close()
			return nil, err
		}
		for _, m := range writeVerbRE.FindAllStringSubmatch(body.String, -1) {
			edges = append(edges, writeEdge{from: host, to: strings.ToLower(m[1]), via: "trigger"})
		}
	}
	if err := trig.Err(); err != nil {
		trig.Close()
		return nil, err
	}
	trig.Close()

	out := map[string]writeEdge{}
	reached := map[string]bool{}
	var queue []string
	for _, tbl := range tables {
		if !forbidden[tbl] {
			reached[tbl] = true
			queue = append(queue, tbl)
		}
	}
	for len(queue) > 0 {
		cur := queue[0]
		queue = queue[1:]
		for _, e := range edges {
			if e.from != cur {
				continue
			}
			if forbidden[e.to] {
				key := e.from + " -> " + e.to
				if _, seen := out[key]; !seen {
					out[key] = e
				}
				continue
			}
			if !reached[e.to] {
				reached[e.to] = true
				queue = append(queue, e.to)
			}
		}
	}
	var holes []string
	for _, e := range out {
		holes = append(holes, fmt.Sprintf("%s 寫入禁區表 %s（%s）", e.from, e.to, e.via))
	}
	sort.Strings(holes)
	return holes, nil
}

func queryStrings(ctx context.Context, db *sql.DB, q string) ([]string, error) {
	rows, err := db.QueryContext(ctx, q)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var s string
		if err := rows.Scan(&s); err != nil {
			return nil, err
		}
		out = append(out, s)
	}
	return out, rows.Err()
}

func forbiddenSet(extra ...string) map[string]bool {
	m := map[string]bool{}
	for k, v := range forbiddenWriteTables {
		m[k] = v
	}
	for _, e := range extra {
		m[e] = true
	}
	return m
}

func TestSchemaHasNoWriteFromAnAllowedTableIntoAForbiddenOne(t *testing.T) {
	t.Parallel()
	dir := makeDataDir(t, schemaguard.PinnedVersion)
	db, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	holes, err := schemaWriteHoles(db, forbiddenSet())
	if err != nil {
		t.Fatal(err)
	}
	if len(holes) != 0 {
		t.Fatalf("schema lets an allowed write reach a forbidden table:\n%s", strings.Join(holes, "\n"))
	}
}

func TestSchemaScanFlagsAPlantedCascadeAndATrigger(t *testing.T) {
	t.Parallel()
	dir := makeDataDir(t, schemaguard.PinnedVersion)
	setupRaw(t, dir,
		"CREATE TABLE planted_child (id TEXT PRIMARY KEY, parent_id TEXT REFERENCES quota_cache(key) ON DELETE CASCADE)",
		"CREATE TRIGGER planted_trig AFTER UPDATE ON quota_cache BEGIN DELETE FROM runs WHERE 0; END",
	)
	db, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	holes, err := schemaWriteHoles(db, forbiddenSet("planted_child"))
	if err != nil {
		t.Fatal(err)
	}
	joined := strings.Join(holes, "\n")
	if !strings.Contains(joined, "quota_cache 寫入禁區表 planted_child") {
		t.Fatalf("cascade into a forbidden child not flagged:\n%s", joined)
	}
	if !strings.Contains(joined, "quota_cache 寫入禁區表 runs") {
		t.Fatalf("trigger write into a forbidden table not flagged:\n%s", joined)
	}
}

func TestSlowWriteTxFailsAtTheBudgetAndCommitsNothing(t *testing.T) {
	t.Parallel()
	dir := makeDataDir(t, schemaguard.PinnedVersion)
	rw := openRWForTest(t, dir)
	ctx := context.WithValue(context.Background(), writeTxBudgetKey{}, 50*time.Millisecond)
	err := WithWriteTx(ctx, rw, func(tx *sql.Tx) error {
		time.Sleep(300 * time.Millisecond)
		_, err := tx.ExecContext(context.Background(), "INSERT INTO quota_cache (key, quota_json, updated_at) VALUES ('slow', '{}', 't')")
		return err
	})
	if !errors.Is(err, ErrWriteTxBudget) {
		t.Fatalf("slow transaction must fail with ErrWriteTxBudget, got %v", err)
	}
	if n := rowCount(t, rw, "SELECT count(*) FROM quota_cache WHERE key = 'slow'"); n != 0 {
		t.Fatalf("slow transaction committed %d rows", n)
	}
}

func TestWithWriteTxRunsAfterCommitActionsOnlyOnSuccess(t *testing.T) {
	t.Parallel()
	dir := makeDataDir(t, schemaguard.PinnedVersion)
	rw := openRWForTest(t, dir)
	ctx := context.Background()
	var seen int
	err := WithWriteTx(ctx, rw, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, "INSERT INTO quota_cache (key, quota_json, updated_at) VALUES ('ok', '{}', 't')")
		return err
	}, func(context.Context) error {
		seen = rowCount(t, rw, "SELECT count(*) FROM quota_cache WHERE key = 'ok'")
		return nil
	})
	if err != nil || seen != 1 {
		t.Fatalf("after-commit action must see the committed row: err=%v seen=%d", err, seen)
	}
	ran := false
	boom := errors.New("boom")
	err = WithWriteTx(ctx, rw, func(tx *sql.Tx) error { return boom }, func(context.Context) error {
		ran = true
		return nil
	})
	if !errors.Is(err, boom) || ran {
		t.Fatalf("failed transaction must not run its after-commit actions: err=%v ran=%v", err, ran)
	}
	err = WithWriteTx(ctx, rw, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, "INSERT INTO quota_cache (key, quota_json, updated_at) VALUES ('kept2', '{}', 't')")
		return err
	}, func(context.Context) error {
		return errors.New("emit down")
	})
	if err != nil {
		t.Fatalf("a failing notification must not fail the committed write: %v", err)
	}
	if n := rowCount(t, rw, "SELECT count(*) FROM quota_cache WHERE key = 'kept2'"); n != 1 {
		t.Fatalf("committed write missing after notification failure: %d", n)
	}
}
