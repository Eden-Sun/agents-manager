package goneburst

import (
	"bytes"
	"context"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisorinbox"
)

func runs(w []Gone) []string {
	var out []string
	for _, g := range w {
		out = append(out, g.RunID)
	}
	return out
}

func TestAnExitWithoutProofIsIgnored(t *testing.T) {
	f := newFx(t)
	for _, r := range f.top("a", "b", "c") {
		f.b.AfterExit(r, "pane exited", nil)
	}
	if len(f.spawned) != 0 || len(f.pushed) != 0 {
		t.Fatalf("沒有 proof 不記：%v", f.spawned)
	}
}

func TestEachCountedReasonCountsAndOthersDoNot(t *testing.T) {
	for _, reason := range []string{"agent not found during reconcile", "pane gone", "pane exited", "workspace closed", "agent not found in default session"} {
		f := newFx(t)
		for _, r := range f.top("a", "b", "c") {
			f.exit(r, reason, false, 0)
		}
		if len(f.pushed) != 1 {
			t.Fatalf("%q 要算：%v", reason, f.pushed)
		}
	}
	f := newFx(t)
	for _, r := range f.top("a", "b", "c") {
		f.exit(r, "stopped", false, 0)
	}
	if len(f.spawned) != 0 {
		t.Fatal("其他原因不算")
	}
}

func TestTheSameBotGoneTwiceAtDifferentTimesKeepsOnlyItsLatestRun(t *testing.T) {
	tb, k, t0 := NewTable(), "k", time.Unix(1000, 0)
	tb.RecordAt(k, Gone{BotID: "a", RunID: "a1", Seen: t0}, t0.Add(secs(10)))
	if w := tb.RecordAt(k, Gone{BotID: "a", RunID: "a2", Seen: t0.Add(secs(5))}, t0.Add(secs(10))); w != nil {
		t.Fatal(w)
	}
	if w := tb.RecordAt(k, Gone{BotID: "b", RunID: "b1", Seen: t0.Add(secs(6))}, t0.Add(secs(10))); w != nil {
		t.Fatalf("同一顆走兩次加另一顆只有兩顆：%v", runs(w))
	}
	if got := runs(tb.m[k].exits); !slices.Equal(got, []string{"a2", "b1"}) {
		t.Fatalf("同一顆只留最新那次：%v", got)
	}
}

func TestForgettingAFilteredRunKeepsTheSameBotsNewerRun(t *testing.T) {
	tb, k, t0 := NewTable(), "k", time.Unix(1000, 0)
	tb.RecordAt(k, Gone{BotID: "a", RunID: "a2", Seen: t0}, t0)
	tb.forget(k, []Gone{{BotID: "a", RunID: "a1"}})
	if got := runs(tb.m[k].exits); !slices.Equal(got, []string{"a2"}) {
		t.Fatalf("只刪那個 run：%v", got)
	}
}

func TestExitsExactly30SecondsApartAreNotOneWave(t *testing.T) {
	tb, k, t0 := NewTable(), "k", time.Unix(1000, 0)
	now := t0.Add(secs(30))
	tb.RecordAt(k, gone("a", t0), now)
	tb.RecordAt(k, gone("b", t0.Add(secs(15))), now)
	if w := tb.RecordAt(k, gone("c", t0.Add(secs(30))), now); w != nil {
		t.Fatalf("剛好 30 秒不同一波：%v", runs(w))
	}
	if w := tb.RecordAt(k, gone("d", t0.Add(secs(30)-time.Millisecond)), now); !slices.Equal(runs(w), []string{"run-a", "run-b", "run-d"}) {
		t.Fatalf("差 1 毫秒就同一波：%v", runs(w))
	}
}

func TestAnExitExactly60SecondsOldIsDroppedOnArrivalAndOnRetention(t *testing.T) {
	tb, k, now := NewTable(), "k", time.Unix(10000, 0)
	tb.RecordAt(k, gone("a", now.Add(-secs(60))), now)
	if _, ok := tb.m[k]; ok {
		t.Fatal("剛好 60 秒前的不收")
	}
	tb.RecordAt(k, gone("b", now), now)
	later := now.Add(secs(60))
	tb.RecordAt(k, gone("c", later), later)
	if got := runs(tb.m[k].exits); !slices.Equal(got, []string{"run-c"}) {
		t.Fatalf("剛好 60 秒的舊紀錄要清：%v", got)
	}
}

func TestTheCooldownEndsExactlyAtItsEnd(t *testing.T) {
	tb, k, t0 := NewTable(), "k", time.Unix(1000, 0)
	for _, b := range []string{"a", "b", "c"} {
		tb.RecordAt(k, gone(b, t0), t0)
	}
	end := t0.Add(Cooldown)
	tb.RecordAt(k, gone("x", end), end)
	tb.RecordAt(k, gone("y", end), end)
	if w := tb.RecordAt(k, gone("z", end), end); !slices.Equal(runs(w), []string{"run-x", "run-y", "run-z"}) {
		t.Fatalf("冷卻剛好到期就能推：%v", runs(w))
	}
}

func TestLateArrivalsAreOrderedByEventTime(t *testing.T) {
	tb, k, t0 := NewTable(), "k", time.Unix(1000, 0)
	now := t0.Add(secs(25))
	tb.RecordAt(k, gone("c", t0.Add(secs(20))), now)
	tb.RecordAt(k, gone("a", t0), now)
	w := tb.RecordAt(k, gone("b", t0.Add(secs(10))), now)
	if !slices.Equal(runs(w), []string{"run-a", "run-b", "run-c"}) {
		t.Fatalf("晚到的照事件時間排：%v", runs(w))
	}
}

func TestTheCapDropsTheOldestRecords(t *testing.T) {
	tb, k, t0 := NewTable(), "k", time.Unix(1000, 0)
	now := t0.Add(secs(50))
	for n := range MaxRecords + 1 {
		tb.RecordAt(k, gone(fmt.Sprintf("b%03d", n), t0.Add(time.Duration(n)*time.Millisecond)), now)
	}
	ex := tb.m[k].exits
	if len(ex) != MaxRecords || ex[0].BotID != "b001" || ex[len(ex)-1].BotID != fmt.Sprintf("b%03d", MaxRecords) {
		t.Fatalf("滿了丟最舊：%d %s..%s", len(ex), ex[0].BotID, ex[len(ex)-1].BotID)
	}
}

func TestAMaintenanceWindowIncludesItsStartAndExcludesItsEnd(t *testing.T) {
	f := newFx(t)
	f.window = []Span{{From: f.iso(10), To: f.iso(5)}}
	if !f.b.inSpan(f.window, f.iso(10)) {
		t.Fatal("開窗那一刻算在窗內")
	}
	if f.b.inSpan(f.window, f.iso(5)) {
		t.Fatal("關窗那一刻不算")
	}
}

func TestMaintenanceIsLookedUpFromTheEarliestExit(t *testing.T) {
	f := newFx(t)
	var asked []string
	spans := f.b.D.Spans
	f.b.D.Spans = func(ctx context.Context, since string) ([]Span, bool) {
		asked = append(asked, since)
		return spans(ctx, since)
	}
	runsIn := f.top("a", "b", "c")
	for i, r := range runsIn {
		f.exit(r, "pane exited", false, 20-i*5)
	}
	if len(asked) != 1 || asked[0] != f.iso(20) {
		t.Fatalf("從最早那顆查起：%v want %s", asked, f.iso(20))
	}
}

func TestAPendingRecheckAloneKeepsTheRecordsPastRetention(t *testing.T) {
	tb, k, t0 := NewTable(), "k", time.Unix(1000, 0)
	for _, b := range []string{"a", "b", "c"} {
		tb.RecordAt(k, gone(b, t0), t0)
	}
	tb.deferRecheck(k)
	late := t0.Add(Retain + secs(10))
	if w := tb.RecordAt(k, gone("d", late), late); !slices.Equal(runs(w), []string{"run-a", "run-b", "run-c"}) {
		t.Fatalf("待重評時保留期不清：%v", runs(w))
	}
}

func TestACancelledRecheckSleepDoesNotEvaluate(t *testing.T) {
	f, k := newFx(t), "/d\x00local"
	for _, b := range []string{"a", "b", "c"} {
		f.b.Table.RecordAt(k, f.mk(b, 5), f.now)
	}
	f.b.Table.deferRecheck(k)
	var slept []time.Duration
	f.b.D.Sleep = func(_ context.Context, d time.Duration) bool { slept = append(slept, d); return false }
	f.b.spawnRecheck(k, "local")
	if len(f.pushed) != 0 || !f.b.Table.m[k].recheck {
		t.Fatalf("sleep 被取消就不評估：%v", f.pushed)
	}
	if !slices.Equal(slept, []time.Duration{5 * time.Second}) {
		t.Fatalf("重評延遲 5 秒：%v", slept)
	}
}

func TestSpansReadEveryCloseKindFromSinceInclusiveUpTo32Notes(t *testing.T) {
	s, _ := newStore(t)
	ctx := context.Background()
	at := "2026-12-11T04:00:00.000Z"
	for n := range 33 {
		kind := CloseNotes[n%len(CloseNotes)]
		id, err := supervisorinbox.AddNote(ctx, s.DB, kind, map[string]any{"opened_at": "2026-12-11T03:00:00.000Z", "until": fmt.Sprintf("2026-12-11T03:%02d:00.000Z", n+1)})
		if err != nil {
			t.Fatal(err)
		}
		s.exec(t, "UPDATE supervisor_notes SET created_at=? WHERE id=?", at, id)
	}
	spans, ok := s.Spans(ctx, at)
	if !ok || len(spans) != 32 {
		t.Fatalf("created_at 等於 since 也讀、最多 32 筆：%d", len(spans))
	}
	var supersededSeen bool
	for _, sp := range spans {
		if sp.To == "2026-12-11T03:03:00.000Z" {
			supersededSeen = true
		}
	}
	if !supersededSeen {
		t.Fatal("superseded 的關窗 note 也要讀")
	}
}

func TestMalformedCloseNotesAreSkippedAndTheRestKept(t *testing.T) {
	s, _ := newStore(t)
	ctx := context.Background()
	for _, body := range []string{
		`{"opened_at":"a","until":"z","x":1e999}`,
		`{"opened_at":"a","until":"z","x":"\uD800"}`,
		`{"opened_at":"b","until":"c"}`,
	} {
		s.exec(t, "INSERT INTO supervisor_notes (supervisor_id, kind, body, created_at) VALUES ('s', 'herdr_maintenance_end', ?, 'm')", body)
	}
	spans, ok := s.Spans(ctx, "")
	if !ok || !slices.Equal(spans, []Span{{From: "b", To: "c"}}) {
		t.Fatalf("壞 note 跳過、好的照讀：%v", spans)
	}
}

func TestANewAlertLogsAWarningOnceAndADuplicateStaysQuiet(t *testing.T) {
	var buf bytes.Buffer
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, nil)))
	t.Cleanup(func() { slog.SetDefault(old) })
	s, _ := newStore(t)
	wave := []Gone{{BotID: "a", RunID: "ra"}, {BotID: "b", RunID: "rb"}, {BotID: "c", RunID: "rc"}}
	for range 2 {
		if err := s.Push(context.Background(), "m4p", wave); err != nil {
			t.Fatal(err)
		}
	}
	out := buf.String()
	if strings.Count(out, "level=WARN") != 1 || !strings.Contains(out, "host=m4p") || !strings.Contains(out, "count=3") {
		t.Fatalf("新告警記一次 warning：%q", out)
	}
}
