package triageledger

import (
	"context"
	"database/sql"
	"reflect"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/testdb"
)

func TestVersionStringKeepsOnlyTheDottedNumber(t *testing.T) {
	cases := map[string]string{
		"2.1.269 (Claude Code)": "2.1.269",
		"[0.9.0] - 2026-09-07":  "0.9.0",
		"v1.0":                  "1.0",
		"0.10.0":                "0.10.0",
	}
	for in, want := range cases {
		if got, ok := VersionString(in); !ok || got != want {
			t.Fatalf("VersionString(%q) = %q %v, want %q", in, got, ok, want)
		}
	}
	for _, bad := range []string{"", "nope", "1..2", "1.x"} {
		if _, ok := VersionString(bad); ok {
			t.Fatalf("%q accepted", bad)
		}
	}
}

func TestVersionOrderIsNumericAndNoneSortsFirst(t *testing.T) {
	a, _ := ParseVersion("0.9.0")
	b, _ := ParseVersion("0.10.0")
	if compareVersions(a, b, true, true) >= 0 {
		t.Fatal("0.9.0 must be older than 0.10.0")
	}
	if compareVersions(nil, nil, false, true) >= 0 {
		t.Fatal("unparseable must sort before a version")
	}
	if compareVersions(nil, nil, false, false) != 0 {
		t.Fatal("two unparseable versions compare equal")
	}
}

func TestCmpTSComparesInstantsNotStrings(t *testing.T) {
	if CmpTS("2026-01-02T00:00:00Z", "2026-01-01T23:00:00+00:00") <= 0 {
		t.Fatal("later instant must compare greater")
	}
	if CmpTS("2026-01-02T00:00:00.000Z", "2026-01-02T00:00:00Z") != 0 {
		t.Fatal("same instant with different precision must be equal")
	}
	if CmpTS("zzz", "aaa") <= 0 {
		t.Fatal("unparseable values fall back to string order")
	}
}

const ledgerSeed = `
INSERT INTO projects (id, path, label, created_at) VALUES ('p1', '/tmp/p1', 'p1', '2026-01-01T00:00:00Z');
INSERT INTO bots (id, project_id, name, kind, hook_token, created_at, parent_bot_id) VALUES
  ('root', 'p1', 'root', 'claude', 't', '2026-01-01T00:00:00Z', NULL),
  ('child', 'p1', 'child', 'claude', 't', '2026-01-01T00:00:00Z', 'root'),
  ('stranger', 'p1', 'stranger', 'claude', 't', '2026-01-01T00:00:00Z', NULL);
INSERT INTO supervisors (id, bot_id, created_at, updated_at) VALUES ('AGM', 'patrol-bot', '2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z');
INSERT INTO supervisor_roles (role, bot_id, created_at, updated_at) VALUES ('responder', 'resp-bot', '2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z');
INSERT INTO release_triage (kind, version, status, entries_json, issue_numbers_json, dispatched_at, assigned_bot_id, dispatch_gen, created_at, updated_at) VALUES
  ('claude', '0.9.0', 'empty', '[]', '[]', NULL, NULL, 0, '2026-01-01', '2026-01-01'),
  ('claude', '0.10.0', 'dispatched', '[{"id":"a1","text":"t","bucket":"kept","categories":["tui"],"rules":["r"]}]', '[]', '2026-01-02', 'root', 1, '2026-01-01', '2026-01-02'),
  ('claude', '0.11.0', 'dispatched', '[]', '[]', '2026-01-03', 'stranger', 1, '2026-01-01', '2026-01-03'),
  ('codex', '1.0.0', 'pending', '[]', '[]', NULL, NULL, 0, '2026-01-01', '2026-01-01');
`

func TestListSortsNewestFirstAndFiltersByKindAndVersion(t *testing.T) {
	_, ro := testdb.Fresh(t, ledgerSeed)
	all, err := List(context.Background(), ro, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, r := range all {
		got = append(got, r.Kind+"@"+r.Version)
	}
	want := []string{"codex@1.0.0", "claude@0.11.0", "claude@0.10.0", "claude@0.9.0"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("order = %v, want %v", got, want)
	}
	kind := "claude"
	version := "0.10.0"
	one, err := List(context.Background(), ro, &kind, &version)
	if err != nil {
		t.Fatal(err)
	}
	if len(one) != 1 || one[0].Entries[0].Bucket != "kept" || *one[0].AssignedBotID != "root" || one[0].DispatchGen != 1 {
		t.Fatalf("filtered = %+v", one)
	}
	none := "missing"
	empty, err := List(context.Background(), ro, &none, nil)
	if err != nil || empty == nil || len(empty) != 0 {
		t.Fatalf("empty = %v %v", empty, err)
	}
}

func TestSeesAllForPatrolAndResponderAndNotOthers(t *testing.T) {
	_, ro := testdb.Fresh(t, ledgerSeed)
	ctx := context.Background()
	for bot, want := range map[string]bool{"patrol-bot": true, "resp-bot": true, "root": false, "stranger": false} {
		all, decided, err := SeesAll(ctx, ro, bot)
		if err != nil || !decided || all != want {
			t.Fatalf("SeesAll(%s) = %v %v %v, want %v", bot, all, decided, err, want)
		}
	}
}

func TestSeesAllIsUndecidedWithoutTheSupervisorRow(t *testing.T) {
	_, ro := testdb.Fresh(t, "")
	if _, decided, err := SeesAll(context.Background(), ro, "anyone"); err != nil || decided {
		t.Fatalf("decided = %v err = %v, want undecided so the caller proxies to Rust", decided, err)
	}
}

func TestBotWithinWalksParentsOnly(t *testing.T) {
	_, ro := testdb.Fresh(t, ledgerSeed)
	ctx := context.Background()
	cases := map[[2]string]bool{
		{"root", "root"}:     true,
		{"child", "root"}:    true,
		{"root", "child"}:    false,
		{"stranger", "root"}: false,
	}
	for pair, want := range cases {
		got, err := BotWithin(ctx, ro, pair[0], pair[1])
		if err != nil || got != want {
			t.Fatalf("BotWithin(%s,%s) = %v %v, want %v", pair[0], pair[1], got, err, want)
		}
	}
}

const seedRows = `
INSERT INTO release_triage (kind, version, status, entries_json, issue_numbers_json, created_at, updated_at)
VALUES ('claude', '2.1.1', 'judged', '[]', '[]', '2026-12-01T00:00:00Z', '2026-12-01T00:00:00Z');
INSERT INTO release_triage (kind, version, status, entries_json, issue_numbers_json, created_at, updated_at)
VALUES ('codex', '2.1.2', 'judged', 'not json', '[]', '2026-12-01T00:00:00Z', '2026-12-01T00:00:00Z');
`

func writer(t *testing.T, dir string) *sql.DB {
	t.Helper()
	rw, err := sql.Open("sqlite", "file:"+db.Path(dir)+"?_pragma=busy_timeout(10000)")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { rw.Close() })
	return rw
}

func TestListFiltersBeforeValidatingLikeTheSQLDid(t *testing.T) {
	_, ro := testdb.Fresh(t, seedRows)
	ctx := context.Background()
	claude := "claude"
	if _, err := List(ctx, ro, &claude, nil); err != nil {
		t.Fatalf("filtered list must not validate the corrupt codex row: %v", err)
	}
	if _, err := List(ctx, ro, nil, nil); err == nil {
		t.Fatal("unfiltered list must fail on the corrupt row")
	}
}

func TestListSeesCommittedChangesAndDoesNotCacheFailures(t *testing.T) {
	dir, ro := testdb.Fresh(t, seedRows)
	ctx := context.Background()
	codex := "codex"
	if _, err := List(ctx, ro, nil, nil); err == nil {
		t.Fatal("corrupt row must fail the unfiltered list")
	}
	rw := writer(t, dir)
	if _, err := rw.Exec(`UPDATE release_triage SET entries_json = '[]' WHERE kind = 'codex'`); err != nil {
		t.Fatal(err)
	}
	rows, err := List(ctx, ro, &codex, nil)
	if err != nil || len(rows) != 1 {
		t.Fatalf("repaired row must validate after the write: rows=%d err=%v", len(rows), err)
	}
	if _, err := rw.Exec(`UPDATE release_triage SET status = 'published' WHERE kind = 'codex'`); err != nil {
		t.Fatal(err)
	}
	rows, err = List(ctx, ro, &codex, nil)
	if err != nil || len(rows) != 1 || rows[0].Status != "published" {
		t.Fatalf("status change must be visible: rows=%v err=%v", rows, err)
	}
}
