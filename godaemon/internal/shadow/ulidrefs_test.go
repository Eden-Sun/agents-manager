package shadow_test

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/shadow"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/testdb"
)

const refsInit = `
INSERT INTO projects (id, path, label, created_at) VALUES ('p', '/p', 'p', '2026-12-10T00:00:00.000Z');
INSERT INTO bots (id, project_id, name, kind, hook_token, created_at) VALUES ('b', 'p', 'b', 'claude', 'h', '2026-12-10T00:00:00.000Z');
INSERT INTO conversations (id, bot_id, created_at) VALUES ('c', 'b', '2026-12-10T00:00:00.000Z');
`

func refsSeed(turns [2]string, replies [2]string, at [2]string) string {
	s := refsInit
	for i := range turns {
		s += fmt.Sprintf(`INSERT INTO turns (id, conversation_id, origin, status, delivery, created_at) VALUES ('%s', 'c', 'external', 'completed', 'ok', '%s');
INSERT INTO messages (id, conversation_id, turn_id, role, content, source, created_at) VALUES ('%s', 'c', '%s', 'assistant', '%s', 'hook', '%s');
`, turns[i], at[i], turns[i][:5]+"M"+turns[i][6:], turns[i], replies[i], at[i])
	}
	return s
}

func diffRefs(t *testing.T, exp, act string, remap bool, slack int64) shadow.DBDiffReport {
	t.Helper()
	_, initDB := testdb.Fresh(t, refsInit)
	_, expDB := testdb.Fresh(t, exp)
	_, actDB := testdb.Fresh(t, act)
	rep, err := shadow.DiffDB(context.Background(), initDB, expDB, actDB, shadow.DiffOptions{
		NormalizeNewULIDs: true, RemapULIDRefs: remap, TimestampSlackMS: slack,
		WriteTimestampWhitelist: []string{"turns.created_at", "messages.created_at"},
		NormalizedULIDs:         map[string]int{},
	})
	if err != nil {
		t.Fatal(err)
	}
	return rep
}

func TestRemapULIDRefsPairsRowsAcrossTables(t *testing.T) {
	at := [2]string{"2026-12-10T00:00:01.000Z", "2026-12-10T00:00:02.000Z"}
	exp := refsSeed([2]string{"01M9FT0000000000000000000A", "01M9FT0000000000000000000B"}, [2]string{"first", "second"}, at)
	act := refsSeed([2]string{"01M9FT000000000000000000ZB", "01M9FT000000000000000000ZA"}, [2]string{"second", "first"}, [2]string{at[1], at[0]})
	if rep := diffRefs(t, exp, act, true, 0); rep.RowsDiff != 0 || rep.RowsMatched != 4 {
		t.Fatalf("paired rows should all match, got %+v", rep.Diffs)
	}
	if rep := diffRefs(t, exp, act, false, 0); rep.RowsDiff == 0 {
		t.Fatal("without reference pairing the swapped ULID order must show a diff")
	}
	wrong := refsSeed([2]string{"01M9FT000000000000000000ZB", "01M9FT000000000000000000ZA"}, [2]string{"second", "changed"}, [2]string{at[1], at[0]})
	if rep := diffRefs(t, exp, wrong, true, 0); rep.RowsDiff != 1 || rep.Diffs[0].Column != "content" {
		t.Fatalf("a changed reply must still be reported once, got %+v", rep.Diffs)
	}
	other := refsSeed([2]string{"01M9FT000000000000000000ZB", "01M9FT000000000000000000ZA"}, [2]string{"third", "fourth"}, [2]string{at[1], at[0]})
	rep := diffRefs(t, exp, other, true, 0)
	kinds := map[string]int{}
	for _, d := range rep.Diffs {
		kinds[d.Kind]++
	}
	if kinds["column_mismatch"] != 0 || kinds["missing_row"] != 2 || kinds["extra_row"] != 2 {
		t.Fatalf("rows whose content pairs with nothing must stay missing/extra, not be paired by position: %v %+v", kinds, rep.Diffs)
	}
}

func TestTimestampSlackOnlyCoversWhitelistedColumnsWithinBound(t *testing.T) {
	ids := [2]string{"01M9FT0000000000000000000A", "01M9FT0000000000000000000B"}
	replies := [2]string{"first", "second"}
	exp := refsSeed(ids, replies, [2]string{"2026-12-10T00:00:01.000Z", "2026-12-10T00:00:05.000Z"})
	near := refsSeed(ids, replies, [2]string{"2026-12-10T00:00:01.400Z", "2026-12-10T00:00:05.000Z"})
	far := refsSeed(ids, replies, [2]string{"2026-12-10T00:00:01.900Z", "2026-12-10T00:00:05.000Z"})
	if rep := diffRefs(t, exp, near, true, 500); rep.RowsDiff != 0 {
		t.Fatalf("400ms apart is inside a 500ms slack, got %+v", rep.Diffs)
	}
	if rep := diffRefs(t, exp, far, true, 500); rep.RowsDiff != 2 {
		t.Fatalf("900ms apart must differ on both rows, got %+v", rep.Diffs)
	}
	if rep := diffRefs(t, exp, near, true, 0); rep.RowsDiff != 2 {
		t.Fatalf("without slack the timestamps must differ, got %+v", rep.Diffs)
	}
}

func TestLifecyclePresetKeepsCallerListsAndDefaults(t *testing.T) {
	mine := []string{"bots"}
	o := shadow.WithLifecyclePreset(shadow.RunOptions{IgnoreDBTables: mine})
	if len(mine) != 1 || mine[0] != "bots" {
		t.Fatalf("preset must not write into the caller's slice: %v", mine)
	}
	if !o.RemapULIDRefs || o.TimestampSlackMS != shadow.LifecycleTimestampSlackMS {
		t.Fatalf("preset must turn on ULID remap and the timestamp slack: %+v", o)
	}
	if !slices.Contains(o.IgnoreWSFields, "run.agent_status_since") {
		t.Fatalf("preset must ignore the SQL wall-clock agent_status_since in ws payloads too: %v", o.IgnoreWSFields)
	}
	if !slices.Contains(o.IgnoreDBTables, "bots") || !slices.Contains(o.IgnoreDBTables, "supervisor_inbox") {
		t.Fatalf("preset must keep the caller's tables and add its own: %v", o.IgnoreDBTables)
	}
	for _, d := range shadow.DefaultBackgroundWSEvents {
		if !slices.Contains(o.BackgroundWSEvents, d) {
			t.Fatalf("preset dropped default background event %s", d)
		}
	}
	for _, d := range shadow.DefaultWriteTimestampFields {
		if !slices.Contains(o.WriteTimestampWhitelist, d) {
			t.Fatalf("preset dropped default write timestamp %s", d)
		}
	}
	if shadow.WithLifecyclePreset(shadow.RunOptions{TimestampSlackMS: 50}).TimestampSlackMS != 50 {
		t.Fatal("an explicit slack wins over the preset")
	}
}

func TestWSSlackReachesTimestampsInsideJSONStringFields(t *testing.T) {
	ev := func(at, other string) []byte {
		return []byte(`{"bot_id":"b","run":{"status_json":"{\"agm_state_at\":\"` + at + `\",\"agent_state\":\"idle\"}","note":"` + other + `"}}`)
	}
	diff := func(exp, act []byte, slack int64) int {
		mask := false
		rep := shadow.DiffWSEvents(
			[]shadow.WSOutEntry{{EventKind: "bot_status", Data: exp}},
			[]shadow.CapturedWSEvent{{EventKind: "bot_status", Data: act}},
			shadow.DiffOptions{TimestampSlackMS: slack, MaskActualDB: mask, WriteTimestampWhitelist: []string{"ws.bot_status.run.status_json.agm_state_at"}},
		)
		return rep.Diff
	}
	base := ev("2026-12-10T15:04:19.783Z", "x")
	if n := diff(base, ev("2026-12-10T15:04:19.780Z", "x"), 500); n != 0 {
		t.Fatalf("a 3ms drift inside status_json is within the slack, got %d diffs", n)
	}
	if n := diff(base, ev("2026-12-10T15:04:21.000Z", "x"), 500); n == 0 {
		t.Fatal("a drift beyond the slack inside status_json must still differ")
	}
	if n := diff(base, ev("2026-12-10T15:04:19.780Z", "x"), 0); n == 0 {
		t.Fatal("without a slack the nested timestamp must match exactly")
	}
	if n := diff(base, []byte(`{"bot_id":"b","run":{"status_json":"{\"agm_state_at\":\"2026-12-10T15:04:19.780Z\",\"agent_state\":\"working\"}","note":"x"}}`), 500); n == 0 {
		t.Fatal("the slack must not hide a different non-timestamp value inside status_json")
	}
}

func TestBackgroundWSEventsAreDroppedOnBothSides(t *testing.T) {
	quota := []byte(`{"host":"local","kind":"claude","quota":{"limit_hit":{"at":"2026-12-10T16:02:42.613Z"}}}`)
	status := []byte(`{"bot_id":"b"}`)
	rep := shadow.DiffWSEvents(
		[]shadow.WSOutEntry{{EventKind: "quota_updated", Data: quota}, {EventKind: "bot_status", Data: status}},
		[]shadow.CapturedWSEvent{{EventKind: "bot_status", Data: status}, {EventKind: "quota_updated", Data: quota}},
		shadow.DiffOptions{},
	)
	if rep.Diff != 0 || rep.Matched != 1 || rep.BackgroundFiltered != 1 || rep.ActualBackground != 1 {
		t.Fatalf("a background event Go also emits must be dropped on both sides: %+v", rep)
	}
	rep = shadow.DiffWSEvents(nil, []shadow.CapturedWSEvent{{EventKind: "bot_status", Data: status}}, shadow.DiffOptions{})
	if rep.Diff != 1 || rep.ActualBackground != 0 {
		t.Fatalf("a foreground extra event must still count: %+v", rep)
	}
}

func TestLifecyclePresetSlacksTimestampsInsideQuotaJSON(t *testing.T) {
	row := func(at, until string) string {
		return `INSERT INTO quota_cache (key, quota_json, updated_at) VALUES ('claude', '{"limit_hit":{"at":"` + at + `","until":"` + until + `","bucket":"five_hour"},"source":"claude-limit-hit"}', '` + at + `');`
	}
	o := shadow.WithLifecyclePreset(shadow.RunOptions{})
	diff := func(exp, act string) int {
		_, initDB := testdb.Fresh(t, refsInit)
		_, expDB := testdb.Fresh(t, refsInit+exp)
		_, actDB := testdb.Fresh(t, refsInit+act)
		rep, err := shadow.DiffDB(context.Background(), initDB, expDB, actDB, o.ComparisonOptions())
		if err != nil {
			t.Fatal(err)
		}
		return rep.RowsDiff
	}
	exp := row("2026-12-10T16:02:42.613Z", "2026-12-10T21:02:42.613Z")
	if n := diff(exp, row("2026-12-10T16:02:42.611Z", "2026-12-10T21:02:42.611Z")); n != 0 {
		t.Fatalf("a 2ms drift inside quota_json is within the preset slack, got %d", n)
	}
	if n := diff(exp, `INSERT INTO quota_cache (key, quota_json, updated_at) VALUES ('claude', '{"limit_hit":{"at":"2026-12-10T16:02:42.613Z","until":"2026-12-10T21:02:42.613Z","bucket":"five_hour"},"source":"claude-limit-hit","seven_day":{"resets_at":"2026-12-10T16:02:42.300Z"}}', '2026-12-10T16:02:42.613Z');`); n != 1 {
		t.Fatalf("a new key inside quota_json must differ, got %d", n)
	}
	if n := diff(exp, row("2026-12-10T16:02:42.611Z", "2026-12-10T22:02:42.611Z")); n != 1 {
		t.Fatalf("a different reset time inside quota_json must still differ, got %d", n)
	}
	if n := diff(row("2026-12-10T16:02:42.613Z", "2026-12-17T16:02:42.613Z"), row("2026-12-10T16:02:42.611Z", "2026-12-17T16:02:42.611Z")); n != 0 {
		t.Fatalf("the at+7d fallback until inside quota_json takes the slack, got %d", n)
	}
	if n := diff(row("2026-12-10T16:02:42.613Z", "2026-12-10T21:02:42.614Z"), row("2026-12-10T16:02:42.611Z", "2026-12-10T21:02:42.612Z")); n != 1 {
		t.Fatalf("an until at at+5h+1ms on both sides is not a fallback, its drift must differ, got %d", n)
	}
	if n := diff(exp, row("2026-12-10T16:02:42.613Z", "2026-12-10T21:02:42.614Z")); n != 1 {
		t.Fatalf("expected at+5h but actual at+5h+1ms is not the same fallback, its 1ms drift must differ, got %d", n)
	}
}

func TestSlackOnlyCoversWhitelistedPaths(t *testing.T) {
	ev := func(at, until string) []byte {
		return []byte(`{"bot_id":"b","run":{"last_api_at":"` + at + `","limit_hit":{"until":"` + until + `"}}}`)
	}
	diff := func(exp, act []byte, list ...string) int {
		return shadow.DiffWSEvents(
			[]shadow.WSOutEntry{{EventKind: "bot_status", Data: exp}},
			[]shadow.CapturedWSEvent{{EventKind: "bot_status", Data: act}},
			shadow.DiffOptions{TimestampSlackMS: 500, WriteTimestampWhitelist: list},
		).Diff
	}
	base := ev("2026-12-10T16:00:00.000Z", "2026-12-10T21:00:00.000Z")
	drift := ev("2026-12-10T16:00:00.300Z", "2026-12-10T21:00:00.000Z")
	if n := diff(base, drift, "turns.created_at"); n == 0 {
		t.Fatalf("a 300ms drift on a path outside the whitelist must differ, got %d", n)
	}
	if n := diff(base, drift, "ws.bot_status.run.last_api_at"); n != 0 {
		t.Fatalf("the whitelisted path takes the slack, got %d", n)
	}
	if n := diff(base, ev("2026-12-10T16:00:00.000Z", "2026-12-10T21:00:00.400Z"), "ws.bot_status.run.last_api_at"); n == 0 {
		t.Fatalf("limit_hit.until is not whitelisted, a 400ms drift must differ, got %d", n)
	}
	if n := diff(base, drift, "ws.bot_status.last_api_at"); n == 0 {
		t.Fatalf("the whitelist matches the full path, not the bare key, got %d", n)
	}
}

func TestDBSlackSkipsColumnsOutsideTheWhitelist(t *testing.T) {
	ids := [2]string{"01M9FT0000000000000000000A", "01M9FT0000000000000000000B"}
	replies := [2]string{"first", "second"}
	exp := refsSeed(ids, replies, [2]string{"2026-12-10T00:00:01.000Z", "2026-12-10T00:00:05.000Z"})
	near := refsSeed(ids, replies, [2]string{"2026-12-10T00:00:01.400Z", "2026-12-10T00:00:05.000Z"})
	_, initDB := testdb.Fresh(t, refsInit)
	_, expDB := testdb.Fresh(t, exp)
	_, actDB := testdb.Fresh(t, near)
	rep, err := shadow.DiffDB(context.Background(), initDB, expDB, actDB, shadow.DiffOptions{
		RemapULIDRefs: true, TimestampSlackMS: 500,
		WriteTimestampWhitelist: []string{"turns.created_at"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if rep.RowsDiff != 1 || rep.Diffs[0].Table != "messages" || rep.Diffs[0].Column != "created_at" {
		t.Fatalf("messages.created_at is not whitelisted, a 400ms drift must differ while turns.created_at is slacked: %+v", rep.Diffs)
	}
}

func TestSlackSkipsTimestampsInArraysOutsideTheWhitelist(t *testing.T) {
	ev := func(at string) []byte { return []byte(`{"bot_id":"b","run":{"seen":["` + at + `"]}}`) }
	diff := func(list ...string) int {
		return shadow.DiffWSEvents(
			[]shadow.WSOutEntry{{EventKind: "bot_status", Data: ev("2026-12-10T16:00:00.000Z")}},
			[]shadow.CapturedWSEvent{{EventKind: "bot_status", Data: ev("2026-12-10T16:00:00.300Z")}},
			shadow.DiffOptions{TimestampSlackMS: 500, WriteTimestampWhitelist: list},
		).Diff
	}
	if n := diff("ws.bot_status.run.last_api_at"); n == 0 {
		t.Fatal("a 300ms drift inside an array outside the whitelist must differ")
	}
	if n := diff("ws.bot_status.run.seen"); n != 0 {
		t.Fatalf("the whitelisted array path takes the slack, got %d", n)
	}
}

func TestLimitUntilSlacksOnlyWhenDerivedFromTheHitTime(t *testing.T) {
	ev := func(at, until string) []byte {
		return []byte(`{"bot_id":"b","limit_hit":{"at":"` + at + `","until":"` + until + `"}}`)
	}
	o := shadow.WithLifecyclePreset(shadow.RunOptions{})
	diff := func(exp, act []byte) int {
		return shadow.DiffWSEvents(
			[]shadow.WSOutEntry{{EventKind: "bot_status", Data: exp}},
			[]shadow.CapturedWSEvent{{EventKind: "bot_status", Data: act}},
			o.ComparisonOptions(),
		).Diff
	}
	if n := diff(ev("2026-12-10T16:02:42.613Z", "2026-12-10T21:02:42.613Z"), ev("2026-12-10T16:02:42.611Z", "2026-12-10T21:02:42.611Z")); n != 0 {
		t.Fatalf("the at+5h fallback until moves with the hit time and takes the slack, got %d", n)
	}
	if n := diff(ev("2026-12-10T16:02:42.613Z", "2026-12-17T16:02:42.613Z"), ev("2026-12-10T16:02:42.611Z", "2026-12-17T16:02:42.611Z")); n != 0 {
		t.Fatalf("the at+7d fallback until takes the slack, got %d", n)
	}
	if n := diff(ev("2026-12-10T16:02:42.613Z", "2026-12-10T19:00:00.000Z"), ev("2026-12-10T16:02:42.611Z", "2026-12-10T19:00:00.300Z")); n == 0 {
		t.Fatal("an upstream resets_at until is not a write time, a 300ms drift must differ")
	}
	if n := diff(ev("2026-12-10T16:02:42.613Z", "2026-12-10T21:02:42.614Z"), ev("2026-12-10T16:02:42.611Z", "2026-12-10T21:02:42.612Z")); n == 0 {
		t.Fatal("an until at at+5h+1ms on both sides is not a fallback, its drift must differ")
	}
	if n := diff(ev("2026-12-10T16:02:42.613Z", "2026-12-17T16:02:42.614Z"), ev("2026-12-10T16:02:42.611Z", "2026-12-17T16:02:42.612Z")); n == 0 {
		t.Fatal("an until at at+7d+1ms on both sides is not a fallback, its drift must differ")
	}
	if n := diff(ev("2026-12-10T16:02:42.613Z", "2026-12-10T21:02:42.613Z"), ev("2026-12-10T16:02:42.613Z", "2026-12-10T21:02:42.614Z")); n == 0 {
		t.Fatal("expected at+5h but actual at+5h+1ms is not the same fallback, its 1ms drift must differ")
	}
}

func TestULIDRefsAgreeWithIDsLearnedFromHTTP(t *testing.T) {
	const e1, e2 = "01M9G2DGE2PX5CJ7G8H2SWW0VD", "01M9G2DGJ295VF0P72TS21PN7P"
	const a1, a2 = "01M9G2DGE5AAAAAAAAAAAAAAAA", "01M9G2DGJ4TRF32EDHJPZ4QNWH"
	at := "2026-12-10T01:00:00.000Z"
	_, initDB := testdb.Fresh(t, refsInit)
	_, expDB := testdb.Fresh(t, refsSeed([2]string{e1, e2}, [2]string{"x", "x"}, [2]string{at, at}))
	_, actDB := testdb.Fresh(t, refsSeed([2]string{a2, a1}, [2]string{"x", "x"}, [2]string{at, at}))
	rep, err := shadow.DiffDB(context.Background(), initDB, expDB, actDB, shadow.DiffOptions{
		NormalizeNewULIDs: true, RemapULIDRefs: true, NormalizedULIDs: map[string]int{},
		ActualIDs: map[string]string{a1: e1, a2: e2},
	})
	if err != nil {
		t.Fatal(err)
	}
	if rep.RowsDiff != 0 {
		t.Fatalf("rows paired through HTTP were reported as different: %+v", rep.Diffs)
	}
}

func TestULIDRefsPairByLearnedIDBeforeContent(t *testing.T) {
	const e1, e2 = "01M9G2DGE2PX5CJ7G8H2SWW0VD", "01M9G2DGJ295VF0P72TS21PN7P"
	const a1, a2 = "01M9G2DGE5AAAAAAAAAAAAAAAA", "01M9G2DGJ4TRF32EDHJPZ4QNWH"
	const early, late = "2026-12-10T01:00:00.000Z", "2026-12-10T02:00:00.000Z"
	_, initDB := testdb.Fresh(t, refsInit)
	_, expDB := testdb.Fresh(t, refsSeed([2]string{e1, e2}, [2]string{"x", "x"}, [2]string{early, late}))
	_, actDB := testdb.Fresh(t, refsSeed([2]string{a1, a2}, [2]string{"x", "x"}, [2]string{late, early}))
	rep, err := shadow.DiffDB(context.Background(), initDB, expDB, actDB, shadow.DiffOptions{
		NormalizeNewULIDs: true, RemapULIDRefs: true, NormalizedULIDs: map[string]int{},
		ActualIDs: map[string]string{a1: e1, a2: e2},
	})
	if err != nil {
		t.Fatal(err)
	}
	if rep.RowsDiff == 0 {
		t.Fatal("two rows whose contents were swapped were paired by content and reported as equal")
	}
}

type existingRowDriver struct{ learned map[string]string }

func (d *existingRowDriver) Handle(_ context.Context, env *shadow.Env, e shadow.TraceEntry) (bool, error) {
	env.IDs.Learn([]byte(`{"id":"`+existingA+`"}`), []byte(`{"id":"`+existingB+`"}`))
	d.learned = env.IDs.Reverse()
	env.RecordHTTP(shadow.CapturedHTTP{
		Seq: e.Seq, TSMs: e.TSMs, Window: env.CurrentWindow(), Method: "GET", RouteOwnedByGo: true,
		RoutePattern: "GET /api/projects/{id}/ledger", ExpectedStatus: 200, ActualStatus: 200,
		ExpectedBody: []byte(`{"created_at":"2026-12-10T00:00:00.100Z"}`),
		ActualBody:   []byte(`{"created_at":"2026-12-10T00:00:00.200Z"}`),
	})
	return true, nil
}

const existingA, existingB = "01M9G2DGE2PX5CJ7G8H2SWW0VD", "01M9G2DGJ295VF0P72TS21PN7P"

func TestRunTreatsInitialRowsAsFixed(t *testing.T) {
	seed := `
INSERT INTO projects (id, path, label, created_at) VALUES ('` + existingA + `', '/a', 'a', '2026-12-10T00:00:00.100Z');
INSERT INTO projects (id, path, label, created_at) VALUES ('` + existingB + `', '/b', 'b', '2026-12-10T00:00:00.100Z');
`
	dir, _ := testdb.Fresh(t, seed)
	end := time.Date(2026, 12, 10, 0, 0, 1, 0, time.UTC).UnixMilli()
	bundle := filepath.Join(t.TempDir(), fmt.Sprintf("boot-%d-55-0", end))
	if err := os.MkdirAll(bundle, 0o700); err != nil {
		t.Fatal(err)
	}
	copySQLiteFile(t, db.Path(dir), filepath.Join(bundle, shadow.InitDBFile))
	copySQLiteFile(t, db.Path(dir), filepath.Join(bundle, shadow.FinalDBFile))
	writeJSONL(t, filepath.Join(bundle, shadow.TraceFile), []any{map[string]any{
		"seq": 1, "kind": "http", "started_ms": end - 1000, "ts_ms": end, "pid": 55, "method": "GET", "path": "/x", "status": 200,
	}})
	d := &existingRowDriver{}
	rep, err := shadow.Run(context.Background(), shadow.RunOptions{BundleDir: bundle, Driver: d})
	if err != nil {
		t.Fatal(err)
	}
	if len(d.learned) != 0 {
		t.Fatalf("ids from init.sqlite3 were paired: %v", d.learned)
	}
	if rep.HTTP.Diff != 1 {
		t.Fatalf("a wrong created_at on a row from init.sqlite3 was tolerated: %+v", rep.HTTP)
	}
}

func TestHTTPPrimaryKeysStayPairedWithoutULIDRefs(t *testing.T) {
	const e1, e2 = "01M9G2DGE2PX5CJ7G8H2SWW0VD", "01M9G2DGJ295VF0P72TS21PN7P"
	const a1, a2 = "01M9G2DGE5AAAAAAAAAAAAAAAA", "01M9G2DGJ4TRF32EDHJPZ4QNWH"
	seed := func(first, second string) string {
		return fmt.Sprintf(`INSERT INTO projects (id,path,label,created_at) VALUES ('%s','/x','x','2026-12-10T01:00:00Z'),('%s','/y','y','2026-12-10T01:00:00Z');`, first, second)
	}
	_, initDB := testdb.Fresh(t, refsInit)
	_, expDB := testdb.Fresh(t, refsInit+seed(e1, e2))
	_, actDB := testdb.Fresh(t, refsInit+seed(a2, a1))
	for _, ids := range []map[string]string{nil, {a1: e1}, {a1: e1, a2: e2}} {
		rep, err := shadow.DiffDB(t.Context(), initDB, expDB, actDB, shadow.DiffOptions{
			NormalizeNewULIDs: true, ActualIDs: ids,
		})
		if err != nil {
			t.Fatal(err)
		}
		if len(ids) == 0 && rep.RowsDiff != 0 || len(ids) > 0 && rep.RowsDiff != 2 {
			t.Errorf("learned=%v differing rows=%d", ids, rep.RowsDiff)
		}
		if slices.ContainsFunc(rep.Diffs, func(d shadow.DBDiffEntry) bool { return d.Kind != "column_mismatch" }) {
			t.Errorf("learned=%v diffs=%+v", ids, rep.Diffs)
		}
	}
}

func TestInitialTimestampsBlockDBAndWSSlack(t *testing.T) {
	const at, near = "2026-12-10T01:00:00.100Z", "2026-12-10T01:00:00.200Z"
	const until, later = "2026-12-10T06:00:00.100Z", "2026-12-10T06:00:00.200Z"
	body := func(start, end string) string {
		return fmt.Sprintf(`{"at":"%s","until":"%s"}`, start, end)
	}
	seed := func(start, end string) string {
		return fmt.Sprintf(`INSERT INTO projects (id,path,label,created_at) VALUES ('x','/x','%s','%s');`, body(start, end), start)
	}
	_, initDB := testdb.Fresh(t, refsInit)
	_, expDB := testdb.Fresh(t, refsInit+seed(at, until))
	_, actDB := testdb.Fresh(t, refsInit+seed(near, later))
	for _, initial := range []string{"", at, near, until, later} {
		o := shadow.DiffOptions{
			TimestampSlackMS: 500, InitialTimestamps: map[string]bool{initial: true},
			WriteTimestampWhitelist: []string{"projects.created_at", "projects.label.at", "ws.test.at"},
			DerivedTimestamps: []shadow.DerivedTimestamp{
				{Path: "projects.label.until", From: "at", Offsets: []time.Duration{5 * time.Hour}},
				{Path: "ws.test.until", From: "at", Offsets: []time.Duration{5 * time.Hour}},
			},
		}
		dbRep, err := shadow.DiffDB(t.Context(), initDB, expDB, actDB, o)
		if err != nil {
			t.Fatal(err)
		}
		wsRep := shadow.DiffWSEvents([]shadow.WSOutEntry{{EventKind: "test", Data: []byte(body(at, until))}}, []shadow.CapturedWSEvent{{EventKind: "test", Data: []byte(body(near, later))}}, o)
		columnDiff := func(name string) bool {
			return slices.ContainsFunc(dbRep.Diffs, func(d shadow.DBDiffEntry) bool { return d.Column == name })
		}
		if columnDiff("created_at") != (initial == at || initial == near) || columnDiff("label") != (initial != "") || (wsRep.Diff > 0) != (initial != "") {
			t.Errorf("initial=%q DB=%+v WS=%d", initial, dbRep.Diffs, wsRep.Diff)
		}
	}
}
