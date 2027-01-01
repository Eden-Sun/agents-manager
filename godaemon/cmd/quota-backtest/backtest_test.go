package main

import (
	"context"
	"database/sql"
	"math"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/quota/forecast"
)

func TestWilson95Bounds(t *testing.T) {
	lo, hi := wilson95(0, 0)
	if lo != 0 || hi != 0 {
		t.Fatalf("expected 0,0 for n=0, got %v,%v", lo, hi)
	}
	lo, hi = wilson95(0, 100)
	if lo != 0 || hi < 0.03 || hi > 0.045 {
		t.Fatalf("expected ~[0, 0.037] for 0/100, got [%v, %v]", lo, hi)
	}
	lo, hi = wilson95(5, 10)
	if math.Abs(lo-0.2366) > 0.01 || math.Abs(hi-0.7634) > 0.01 {
		t.Fatalf("unexpected CI for 5/10: [%v, %v]", lo, hi)
	}
}

func TestBucketMatchesPoolAndHitCounting(t *testing.T) {
	if bucketMatchesPool("", "five_hour") {
		t.Fatalf("unbucketed hit must not match five_hour blindly")
	}
	if !bucketMatchesPool("five_hour", "five_hour") {
		t.Fatalf("five_hour should match five_hour")
	}
	if bucketMatchesPool("seven_day", "five_hour") || bucketMatchesPool("claude_gpt_weekly", "claude_gpt_five_hour") {
		t.Fatalf("weekly bucket must never match 5h pool")
	}

	t0 := time.Date(2026, 12, 28, 0, 0, 0, 0, time.UTC)
	w := forecast.Window{ResetsAt: t0.Add(5 * time.Hour), FirstAt: t0, LastAt: t0.Add(4*time.Hour + 50*time.Minute), MaxUsed: 50}
	hits := []limitHitEvent{
		{ID: 1, At: t0.Add(-2 * time.Minute), Bucket: "five_hour"},
		{ID: 2, At: t0.Add(2 * time.Hour), Bucket: "five_hour"},
		{ID: 3, At: t0.Add(3 * time.Hour), Bucket: "seven_day"},
	}
	used := map[int]bool{}
	conf, hitUnc, outUnc := matchWindowHitOnce(hits, used, w, forecast.LogicalFiveHour, 5*time.Hour)
	if !conf || hitUnc || outUnc {
		t.Fatalf("expected confirmed=true hitUnc=false outUnc=false, got %v %v %v", conf, hitUnc, outUnc)
	}
	if used[1] {
		t.Fatalf("hit before winStart must not match (no 5m margin)")
	}
	if !used[2] {
		t.Fatalf("hit inside window should be marked used")
	}
	conf2, _, _ := matchWindowHitOnce(hits, used, w, forecast.LogicalFiveHour, 5*time.Hour)
	if conf2 {
		t.Fatalf("same hit must not be counted twice")
	}

	unbucketed := []limitHitEvent{{ID: 4, At: t0.Add(2 * time.Hour), Bucket: ""}}
	confU, hitUncU, outUncU := matchWindowHitOnce(unbucketed, map[int]bool{}, w, forecast.LogicalFiveHour, 5*time.Hour)
	if confU || !hitUncU || !outUncU {
		t.Fatalf("unbucketed hit on non-99%% window should be uncertain, got conf=%v hitUnc=%v outUnc=%v", confU, hitUncU, outUncU)
	}
}

func TestTargetWindowMatchAndHoldoutOrder(t *testing.T) {
	t0 := time.Date(2026, 12, 28, 0, 0, 0, 0, time.UTC)
	targetReset := t0.Add(5 * time.Hour)
	wrongReset := t0.Add(10 * time.Hour)
	prefix := []forecast.Sample{
		{At: t0.Add(2 * time.Hour), Used: 40, ResetsAt: wrongReset, Source: "local"},
	}
	if _, ok := latestSampleForTarget(prefix, t0.Add(2*time.Hour+10*time.Minute), targetReset, 5*time.Hour); ok {
		t.Fatalf("reading from wrong window must not be scored for target window")
	}

	methods := []forecast.Method{forecast.MethodHand, forecast.MethodBurstP75, forecast.MethodBurstP90}
	totals := map[forecast.Method]evalStats{
		forecast.MethodHand:     {Ample: 20, AmpleRanOut: 1, Short: 5, ShortDidNot: 1},
		forecast.MethodBurstP75: {Ample: 18, AmpleRanOut: 1, Short: 6, ShortDidNot: 2},
		forecast.MethodBurstP90: {Ample: 12, AmpleRanOut: 1, Short: 10, ShortDidNot: 5},
	}
	chosen, tooSmall := chooseHoldoutMethod(methods, totals)
	if chosen != forecast.MethodHand {
		t.Fatalf("tie on ample_ran_out should pick fewest false short / simplest (hand), got %s", chosen)
	}
	if !tooSmall {
		t.Fatalf("ample<30 fold should report tooSmall=true")
	}
}

func TestStaleReadingOfRightWindowIsNotWrongWindow(t *testing.T) {
	t0 := time.Date(2026, 12, 28, 0, 0, 0, 0, time.UTC)
	targetReset := t0.Add(5 * time.Hour)
	prefix := []forecast.Sample{
		{At: t0.Add(1 * time.Hour), Used: 30, ResetsAt: targetReset, Source: "local"},
	}
	tScore := t0.Add(2*time.Hour + 30*time.Minute)
	got, ok := latestSampleForTarget(prefix, tScore, targetReset, 5*time.Hour)
	if !ok {
		t.Fatalf("stale reading of right window must still match target window (so Evaluate scores it as unknown)")
	}
	if got.Used != 30 {
		t.Fatalf("expected used=30, got %v", got.Used)
	}
}

func TestResolveHitBucketByObservedReset(t *testing.T) {
	atUTC := time.Date(2026, 12, 27, 6, 1, 56, 0, time.UTC)
	codexStreams := map[string]*forecast.LogicalStream{
		forecast.LogicalFiveHour: {
			Pool:    forecast.LogicalFiveHour,
			Class:   forecast.Pool5h,
			Samples: []forecast.Sample{{At: atUTC.Add(-1 * time.Minute), Used: 100, ResetsAt: time.Date(2026, 12, 27, 6, 35, 4, 0, time.UTC)}},
		},
		forecast.LogicalSevenDay: {
			Pool:    forecast.LogicalSevenDay,
			Class:   forecast.PoolWeekly,
			Samples: []forecast.Sample{{At: atUTC.Add(-1 * time.Minute), Used: 14, ResetsAt: time.Date(2027, 1, 3, 1, 35, 4, 0, time.UTC)}},
		},
	}
	b1, _ := resolveHitBucket("codex", "codex", "ERROR: You’ve hit your usage limit. ... or try again at 6:35 AM.", atUTC, nil, codexStreams)
	if b1 != "five_hour" {
		t.Fatalf("expected five_hour when only 5h observed reset fits 6:35 AM, got %q", b1)
	}

	bothFitStreams := map[string]*forecast.LogicalStream{
		forecast.LogicalFiveHour: {
			Pool:    forecast.LogicalFiveHour,
			Class:   forecast.Pool5h,
			Samples: []forecast.Sample{{At: atUTC.Add(-1 * time.Minute), Used: 90, ResetsAt: time.Date(2026, 12, 27, 6, 35, 4, 0, time.UTC)}},
		},
		forecast.LogicalSevenDay: {
			Pool:    forecast.LogicalSevenDay,
			Class:   forecast.PoolWeekly,
			Samples: []forecast.Sample{{At: atUTC.Add(-1 * time.Minute), Used: 90, ResetsAt: time.Date(2026, 12, 27, 6, 35, 4, 0, time.UTC)}},
		},
	}
	if bBoth, _ := resolveHitBucket("codex", "codex", "ERROR: You’ve hit your usage limit. ... or try again at 6:35 AM.", atUTC, nil, bothFitStreams); bBoth != "" {
		t.Fatalf("both 5h and 7d fitting must be uncertain, got %q", bBoth)
	}
	if bNone, _ := resolveHitBucket("codex", "codex", "ERROR: You’ve hit your usage limit. ... or try again at 9:15 AM.", atUTC, nil, codexStreams); bNone != "" {
		t.Fatalf("neither 5h nor 7d fitting must be uncertain, got %q", bNone)
	}

	atAgy := time.Date(2026, 12, 28, 22, 33, 59, 0, time.UTC)
	agyStreams := map[string]*forecast.LogicalStream{
		forecast.LogicalClaudeGPTFiveHour: {
			Pool:    forecast.LogicalClaudeGPTFiveHour,
			Class:   forecast.Pool5h,
			Samples: []forecast.Sample{{At: atAgy.Add(-1 * time.Minute), Used: 20, ResetsAt: atAgy.Add(4 * time.Hour)}},
		},
		forecast.LogicalClaudeGPTSevenDay: {
			Pool:    forecast.LogicalClaudeGPTSevenDay,
			Class:   forecast.PoolWeekly,
			Samples: []forecast.Sample{{At: atAgy.Add(-1 * time.Minute), Used: 100, ResetsAt: atAgy.Add(149*time.Hour + 2*time.Minute + 57*time.Second)}},
		},
		forecast.LogicalFiveHour: {
			Pool:    forecast.LogicalFiveHour,
			Class:   forecast.Pool5h,
			Samples: []forecast.Sample{{At: atAgy.Add(-1 * time.Minute), Used: 100, ResetsAt: atAgy.Add(1*time.Hour + 5*time.Minute + 32*time.Second)}},
		},
		forecast.LogicalSevenDay: {
			Pool:    forecast.LogicalSevenDay,
			Class:   forecast.PoolWeekly,
			Samples: []forecast.Sample{{At: atAgy.Add(-1 * time.Minute), Used: 35, ResetsAt: atAgy.Add(96 * time.Hour)}},
		},
	}
	b3, _ := resolveHitBucket("agy", "agy", "Third-party quota reached. Resets in 149h2m57s.", atAgy, nil, agyStreams)
	if b3 != "claude_gpt_weekly" {
		t.Fatalf("expected claude_gpt_weekly, got %q", b3)
	}
	b4, _ := resolveHitBucket("agy", "agy", "Individual quota reached. Resets in 1h5m32s.", atAgy, nil, agyStreams)
	if b4 != "gemini" {
		t.Fatalf("expected gemini, got %q", b4)
	}
}

func newTestBacktestDB(t *testing.T) *sql.DB {
	t.Helper()
	conn, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatalf("open memory sqlite: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	schema := `
		CREATE TABLE quota_cache (key TEXT PRIMARY KEY, quota_json TEXT NOT NULL);
		CREATE TABLE quota_samples (
			key TEXT NOT NULL, pool TEXT NOT NULL, plan TEXT NOT NULL DEFAULT '',
			five_used REAL NOT NULL, five_resets_at TEXT NOT NULL,
			week_used REAL NOT NULL, week_resets_at TEXT NOT NULL,
			at TEXT NOT NULL
		);
		CREATE TABLE bots (id TEXT PRIMARY KEY, kind TEXT NOT NULL, identity TEXT);
		CREATE TABLE conversations (id TEXT PRIMARY KEY, bot_id TEXT NOT NULL);
		CREATE TABLE runs (id TEXT PRIMARY KEY, bot_id TEXT NOT NULL, runtime_identity TEXT, started_at TEXT NOT NULL, ended_at TEXT);
		CREATE TABLE turns (id TEXT PRIMARY KEY, run_id TEXT);
		CREATE TABLE messages (id TEXT PRIMARY KEY, conversation_id TEXT NOT NULL, turn_id TEXT, source TEXT NOT NULL, content TEXT NOT NULL, created_at TEXT NOT NULL);
	`
	if _, err := conn.Exec(schema); err != nil {
		t.Fatalf("create schema: %v", err)
	}
	return conn
}

func findSummary(t *testing.T, rep *backtestReport, class, method, point string) methodSummary {
	t.Helper()
	for _, s := range rep.Summaries {
		if s.Class == class && s.Method == method && s.Point == point {
			return s
		}
	}
	t.Fatalf("summary not found: %s %s %s", class, method, point)
	return methodSummary{}
}

func TestCausalScoringPointIgnoresLaterResetShift(t *testing.T) {
	conn := newTestBacktestDB(t)
	ins := `INSERT INTO quota_samples (key, pool, five_used, five_resets_at, week_used, week_resets_at, at) VALUES (?, 'main', ?, ?, 10, '2027-01-03T00:00:00.000Z', ?)`
	rows := []struct {
		at    string
		used  float64
		reset string
	}{
		{"2026-12-28T00:10:00.000Z", 5, "2026-12-28T05:00:00.000Z"},
		{"2026-12-28T02:25:00.000Z", 20, "2026-12-28T05:00:00.000Z"},
		{"2026-12-28T02:30:01.000Z", 99, "2026-12-28T05:00:00.000Z"},
		{"2026-12-28T04:30:00.000Z", 99, "2026-12-28T05:00:05.000Z"},
		{"2026-12-28T05:10:00.000Z", 1, "2026-12-28T10:00:00.000Z"},
	}
	for _, r := range rows {
		if _, err := conn.Exec(ins, "codex", r.used, r.reset, r.at); err != nil {
			t.Fatalf("insert sample: %v", err)
		}
	}
	rep, err := runBacktest(context.Background(), conn)
	if err != nil {
		t.Fatalf("runBacktest: %v", err)
	}
	s50 := findSummary(t, rep, "5h", "hand", "50%")
	if s50.Total.Scored != 1 || s50.Total.AlreadyExhausted != 0 {
		t.Fatalf("50%% scoring must freeze at 02:30:00 (used=20, scored=1, a98=0) despite 04:30 reset shift to 05:00:05; got scored=%d a98=%d", s50.Total.Scored, s50.Total.AlreadyExhausted)
	}
}

func TestHitBucketByObservedResetAndNoFutureCache(t *testing.T) {
	conn := newTestBacktestDB(t)
	ins := `INSERT INTO quota_samples (key, pool, five_used, five_resets_at, week_used, week_resets_at, at) VALUES (?, 'main', ?, ?, ?, ?, ?)`
	samples := []struct {
		at, fRst, wRst string
		fUsed, wUsed   float64
	}{
		{"2026-12-28T00:10:00.000Z", "2026-12-28T05:00:00.000Z", "2026-12-28T04:00:00.000Z", 10, 80},
		{"2026-12-28T02:20:00.000Z", "2026-12-28T05:00:00.000Z", "2026-12-28T04:00:00.000Z", 20, 99},
		{"2026-12-28T04:50:00.000Z", "2026-12-28T05:00:00.000Z", "2027-01-04T04:00:00.000Z", 25, 5},
		{"2026-12-28T06:00:00.000Z", "2026-12-28T11:00:00.000Z", "2027-01-04T04:00:00.000Z", 1, 5},
	}
	for _, s := range samples {
		if _, err := conn.Exec(ins, "codex", s.fUsed, s.fRst, s.wUsed, s.wRst, s.at); err != nil {
			t.Fatalf("insert sample: %v", err)
		}
	}
	if _, err := conn.Exec(`INSERT INTO bots (id, kind, identity) VALUES ('b1', 'codex', '')`); err != nil {
		t.Fatalf("insert bot: %v", err)
	}
	if _, err := conn.Exec(`INSERT INTO conversations (id, bot_id) VALUES ('c1', 'b1')`); err != nil {
		t.Fatalf("insert conv: %v", err)
	}
	if _, err := conn.Exec(`INSERT INTO runs (id, bot_id, runtime_identity, started_at) VALUES ('r1', 'b1', '', '2026-12-28T00:00:00.000Z')`); err != nil {
		t.Fatalf("insert run: %v", err)
	}
	if _, err := conn.Exec(`INSERT INTO turns (id, run_id) VALUES ('t1', 'r1')`); err != nil {
		t.Fatalf("insert turn: %v", err)
	}
	if _, err := conn.Exec(`INSERT INTO messages (id, conversation_id, turn_id, source, content, created_at) VALUES ('m1', 'c1', 't1', 'system', 'ERROR: You''ve hit your usage limit. try again at 4:00 AM.', '2026-12-28T01:00:00.000Z')`); err != nil {
		t.Fatalf("insert msg: %v", err)
	}

	rep, err := runBacktest(context.Background(), conn)
	if err != nil {
		t.Fatalf("runBacktest: %v", err)
	}
	s50 := findSummary(t, rep, "5h", "hand", "50%")
	if s50.Total.RealLimitHits != 0 || s50.Total.RanOutAny != 0 {
		t.Fatalf("weekly hit 3h before weekly reset must not be classified as 5h hit; got hits=%d ranOut=%d", s50.Total.RealLimitHits, s50.Total.RanOutAny)
	}

	conn2 := newTestBacktestDB(t)
	for _, s := range []struct {
		at, fRst, wRst string
		fUsed, wUsed   float64
	}{
		{"2026-12-28T00:10:00.000Z", "2026-12-28T05:00:00.000Z", "2027-01-03T05:00:00.000Z", 10, 10},
		{"2026-12-28T02:25:00.000Z", "2026-12-28T05:00:00.000Z", "2027-01-03T05:00:00.000Z", 20, 10},
		{"2026-12-28T04:50:00.000Z", "2026-12-28T05:00:00.000Z", "2027-01-03T05:00:00.000Z", 99, 10},
		{"2026-12-28T06:00:00.000Z", "2026-12-28T11:00:00.000Z", "2027-01-03T05:00:00.000Z", 1, 10},
	} {
		if _, err := conn2.Exec(ins, "codex", s.fUsed, s.fRst, s.wUsed, s.wRst, s.at); err != nil {
			t.Fatalf("insert sample: %v", err)
		}
	}
	if _, err := conn2.Exec(`INSERT INTO quota_cache (key, quota_json) VALUES ('codex', '{"limit_hit":{"at":"2026-12-28T02:40:00.000Z","until":"2026-12-28T05:00:00.000Z","bucket":"five_hour"}}')`); err != nil {
		t.Fatalf("insert cache: %v", err)
	}
	if _, err := conn2.Exec(`INSERT INTO bots (id, kind, identity) VALUES ('b1', 'codex', '')`); err != nil {
		t.Fatalf("insert bot: %v", err)
	}
	if _, err := conn2.Exec(`INSERT INTO conversations (id, bot_id) VALUES ('c1', 'b1')`); err != nil {
		t.Fatalf("insert conv: %v", err)
	}
	if _, err := conn2.Exec(`INSERT INTO runs (id, bot_id, runtime_identity, started_at) VALUES ('r1', 'b1', '', '2026-12-28T00:00:00.000Z')`); err != nil {
		t.Fatalf("insert run: %v", err)
	}
	if _, err := conn2.Exec(`INSERT INTO turns (id, run_id) VALUES ('t1', 'r1')`); err != nil {
		t.Fatalf("insert turn: %v", err)
	}
	if _, err := conn2.Exec(`INSERT INTO messages (id, conversation_id, turn_id, source, content, created_at) VALUES ('m1', 'c1', 't1', 'system', 'ERROR: You''ve hit your usage limit.', '2026-12-28T02:20:00.000Z')`); err != nil {
		t.Fatalf("insert msg: %v", err)
	}
	rep2, err := runBacktest(context.Background(), conn2)
	if err != nil {
		t.Fatalf("runBacktest future cache: %v", err)
	}
	s50_2 := findSummary(t, rep2, "5h", "hand", "50%")
	if s50_2.Total.AlreadyExhausted != 0 || s50_2.Total.Scored != 1 {
		t.Fatalf("cache hit 10m after 50%% scoring point must not leak into limitHitActiveAt; got a98=%d scored=%d", s50_2.Total.AlreadyExhausted, s50_2.Total.Scored)
	}
	if s50_2.Total.RealLimitHits != 1 {
		t.Fatalf("cache hit itself inside window should still count as confirmed hit, got hits=%d", s50_2.Total.RealLimitHits)
	}

	conn3 := newTestBacktestDB(t)
	for _, s := range []struct {
		at, fRst, wRst string
		fUsed, wUsed   float64
	}{
		{"2026-12-28T00:10:00.000Z", "2026-12-28T05:00:00.000Z", "2026-12-28T05:00:00.000Z", 10, 80},
		{"2026-12-28T02:25:00.000Z", "2026-12-28T05:00:00.000Z", "2026-12-28T05:00:00.000Z", 40, 90},
		{"2026-12-28T04:50:00.000Z", "2026-12-28T05:00:00.000Z", "2026-12-28T05:00:00.000Z", 99, 99},
		{"2026-12-28T06:00:00.000Z", "2026-12-28T11:00:00.000Z", "2027-01-04T05:00:00.000Z", 1, 1},
	} {
		if _, err := conn3.Exec(ins, "codex", s.fUsed, s.fRst, s.wUsed, s.wRst, s.at); err != nil {
			t.Fatalf("insert sample: %v", err)
		}
	}
	if _, err := conn3.Exec(`INSERT INTO bots (id, kind, identity) VALUES ('b1', 'codex', '')`); err != nil {
		t.Fatalf("insert bot: %v", err)
	}
	if _, err := conn3.Exec(`INSERT INTO conversations (id, bot_id) VALUES ('c1', 'b1')`); err != nil {
		t.Fatalf("insert conv: %v", err)
	}
	if _, err := conn3.Exec(`INSERT INTO runs (id, bot_id, runtime_identity, started_at) VALUES ('r1', 'b1', '', '2026-12-28T00:00:00.000Z')`); err != nil {
		t.Fatalf("insert run: %v", err)
	}
	if _, err := conn3.Exec(`INSERT INTO turns (id, run_id) VALUES ('t1', 'r1')`); err != nil {
		t.Fatalf("insert turn: %v", err)
	}
	if _, err := conn3.Exec(`INSERT INTO messages (id, conversation_id, turn_id, source, content, created_at) VALUES ('m1', 'c1', 't1', 'system', 'ERROR: You''ve hit your usage limit. try again at 5:00 AM.', '2026-12-28T03:00:00.000Z')`); err != nil {
		t.Fatalf("insert msg: %v", err)
	}
	rep3, err := runBacktest(context.Background(), conn3)
	if err != nil {
		t.Fatalf("runBacktest ambiguous hit: %v", err)
	}
	s50_3 := findSummary(t, rep3, "5h", "hand", "50%")
	if s50_3.Total.RealLimitHits != 0 || s50_3.Total.UncertainHits != 1 {
		t.Fatalf("ambiguous hit where both 5h and 7d fit must be counted in UncertainHits (1) and never as RealLimitHits (0); got hits=%d hun=%d", s50_3.Total.RealLimitHits, s50_3.Total.UncertainHits)
	}
}

func TestProviderQualifiedAliasesAndUnknownHistoricalIdentity(t *testing.T) {
	conn := newTestBacktestDB(t)
	if _, err := conn.Exec(`INSERT INTO quota_cache (key, quota_json) VALUES ('claude', '{"account":"shared@example.com"}'), ('codex', '{"account":"shared@example.com"}'), ('m4p/claude', '{"account":"shared@example.com"}')`); err != nil {
		t.Fatalf("insert cache: %v", err)
	}
	alias, _, err := loadQuotaCache(context.Background(), conn)
	if err != nil {
		t.Fatalf("loadQuotaCache: %v", err)
	}
	if alias["codex"] == "claude" || alias["claude"] == "codex" {
		t.Fatalf("claude/x and codex/x must remain separate accounts, got alias=%v", alias)
	}

	if _, err := conn.Exec(`INSERT INTO bots (id, kind, identity) VALUES ('b1', 'codex', 'co1')`); err != nil {
		t.Fatalf("insert bot: %v", err)
	}
	if _, err := conn.Exec(`INSERT INTO conversations (id, bot_id) VALUES ('c1', 'b1')`); err != nil {
		t.Fatalf("insert conv: %v", err)
	}
	if _, err := conn.Exec(`INSERT INTO runs (id, bot_id, runtime_identity, started_at) VALUES ('r1', 'b1', NULL, '2026-12-28T00:00:00.000Z')`); err != nil {
		t.Fatalf("insert run: %v", err)
	}
	if _, err := conn.Exec(`INSERT INTO turns (id, run_id) VALUES ('t1', 'r1')`); err != nil {
		t.Fatalf("insert turn: %v", err)
	}
	if _, err := conn.Exec(`INSERT INTO messages (id, conversation_id, turn_id, source, content, created_at) VALUES ('m1', 'c1', 't1', 'system', 'ERROR: You''ve hit your usage limit. try again at 5:00 AM.', '2026-12-28T02:00:00.000Z')`); err != nil {
		t.Fatalf("insert msg: %v", err)
	}
	hits, err := loadLimitHitMessages(context.Background(), conn, time.Date(2026, 12, 27, 0, 0, 0, 0, time.UTC))
	if err != nil {
		t.Fatalf("loadLimitHitMessages: %v", err)
	}
	if len(hits) != 1 {
		t.Fatalf("expected 1 hit, got %d", len(hits))
	}
	if hits[0].Base != "" || !hits[0].AccountUncertain {
		t.Fatalf("unknown historical identity must not fall back to today's bot identity or default; got base=%q uncertain=%v", hits[0].Base, hits[0].AccountUncertain)
	}
}

func TestExactResetBoundaryHitBelongsToNewWindow(t *testing.T) {
	t0 := time.Date(2026, 12, 28, 0, 0, 0, 0, time.UTC)
	w1 := forecast.Window{ResetsAt: t0.Add(5 * time.Hour), FirstAt: t0, LastAt: t0.Add(4*time.Hour + 50*time.Minute), MaxUsed: 50}
	w2 := forecast.Window{ResetsAt: t0.Add(10 * time.Hour), FirstAt: t0.Add(5 * time.Hour), LastAt: t0.Add(9*time.Hour + 50*time.Minute), MaxUsed: 50}
	hits := []limitHitEvent{{ID: 1, At: t0.Add(5 * time.Hour), Bucket: "five_hour"}}
	used := map[int]bool{}
	c1, _, _ := matchWindowHitOnce(hits, used, w1, forecast.LogicalFiveHour, 5*time.Hour)
	if c1 {
		t.Fatalf("hit exactly at w1.ResetsAt must not belong to old window w1 (half-open)")
	}
	c2, _, _ := matchWindowHitOnce(hits, used, w2, forecast.LogicalFiveHour, 5*time.Hour)
	if !c2 {
		t.Fatalf("hit exactly at w1.ResetsAt (= w2 start) must belong to new window w2")
	}
}

func TestCachedHitRequiresObservedResetAgreement(t *testing.T) {
	at := time.Date(2026, 12, 28, 5, 10, 0, 0, time.UTC)
	expired5hCache := []limitHitEvent{
		{
			Base:   "codex",
			Kind:   "codex",
			At:     at.Add(-20 * time.Minute),
			Until:  at.Add(-10 * time.Minute),
			Bucket: "five_hour",
			Source: "quota_cache",
		},
	}
	streams := map[string]*forecast.LogicalStream{
		forecast.LogicalFiveHour: {
			Pool:    forecast.LogicalFiveHour,
			Class:   forecast.Pool5h,
			Samples: []forecast.Sample{{At: at.Add(-2 * time.Minute), Used: 5, ResetsAt: time.Date(2026, 12, 28, 10, 0, 0, 0, time.UTC)}},
		},
		forecast.LogicalSevenDay: {
			Pool:    forecast.LogicalSevenDay,
			Class:   forecast.PoolWeekly,
			Samples: []forecast.Sample{{At: at.Add(-2 * time.Minute), Used: 100, ResetsAt: time.Date(2026, 12, 28, 8, 0, 0, 0, time.UTC)}},
		},
	}

	bktWeekly, _ := resolveHitBucket("codex", "codex", "ERROR: You’ve hit your usage limit. try again at 8:00 AM.", at, expired5hCache, streams)
	if bktWeekly != "seven_day" {
		t.Fatalf("expired 5h cache hit 20m earlier must not override message fitting only weekly reset; got %q", bktWeekly)
	}

	bktUncertain, _ := resolveHitBucket("codex", "codex", "ERROR: You’ve hit your usage limit.", at, expired5hCache, streams)
	if bktUncertain != "" {
		t.Fatalf("cached bucket whose reset disagrees with observed boundary must be uncertain, got %q", bktUncertain)
	}

	matchingCache := []limitHitEvent{
		{
			Base:   "codex",
			Kind:   "codex",
			At:     at.Add(-10 * time.Minute),
			Until:  time.Date(2026, 12, 28, 10, 0, 0, 0, time.UTC),
			Bucket: "five_hour",
			Source: "quota_cache",
		},
	}
	bktAgree, untilAgree := resolveHitBucket("codex", "codex", "ERROR: You’ve hit your usage limit.", at, matchingCache, streams)
	if bktAgree != "five_hour" || !untilAgree.Equal(matchingCache[0].Until) {
		t.Fatalf("cached bucket agreeing with observed reset boundary must match five_hour, got %q %v", bktAgree, untilAgree)
	}
}
