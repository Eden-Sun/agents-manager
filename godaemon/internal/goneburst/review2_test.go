package goneburst

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"testing"
	"time"
)

func TestASpansReadErrorIsNotOK(t *testing.T) {
	s, _ := newStore(t)
	s.exec(t, "INSERT INTO herdr_maintenance (id, opened_at, until, opened_by, reason) VALUES (1,'a','z','p','r')")
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if sp, ok := s.Spans(ctx, ""); ok {
		t.Fatalf("讀不到要回 false：%v", sp)
	}
}

func TestAnyMaintenanceColumnThatIsNotUTF8TextMakesTheWindowsUnreadable(t *testing.T) {
	win := map[string]string{"opened_at": "'a'", "until": "'z'", "opened_by": "'p'", "reason": "'r'"}
	note := map[string]string{"body": `'{"opened_at":"b","until":"c"}'`, "created_at": "'m'"}
	bad := map[string]func(good string) string{
		"非 UTF-8": func(string) string { return "CAST(X'61FF' AS TEXT)" },
		"BLOB":    func(good string) string { return "CAST(" + good + " AS BLOB)" },
	}
	for _, col := range []string{"opened_at", "until", "opened_by", "reason", "body", "created_at"} {
		for kind, mk := range bad {
			t.Run(col+"/"+kind, func(t *testing.T) {
				s, _ := newStore(t)
				w, n := maps.Clone(win), maps.Clone(note)
				if _, ok := w[col]; ok {
					w[col] = mk(w[col])
				} else {
					n[col] = mk(n[col])
				}
				s.exec(t, "INSERT INTO supervisor_notes (supervisor_id, kind, body, created_at) VALUES ('s','herdr_maintenance_end','{\"opened_at\":\"x\",\"until\":\"y\"}','l')")
				s.exec(t, "INSERT INTO herdr_maintenance (id, opened_at, until, opened_by, reason) VALUES (1,"+w["opened_at"]+","+w["until"]+","+w["opened_by"]+","+w["reason"]+")")
				s.exec(t, "INSERT INTO supervisor_notes (supervisor_id, kind, body, created_at) VALUES ('s','herdr_maintenance_end',"+n["body"]+","+n["created_at"]+")")
				if sp, ok := s.Spans(context.Background(), ""); ok {
					t.Fatalf("Rust 以 sqlx 解 String：非 TEXT 或非 UTF-8 整批回 None，全波當作維護中：%v", sp)
				}
			})
		}
	}
	s, _ := newStore(t)
	s.exec(t, "INSERT INTO herdr_maintenance (id, opened_at, until, opened_by, reason) VALUES (1,'a','z','p','r')")
	s.exec(t, "INSERT INTO supervisor_notes (supervisor_id, kind, body, created_at) VALUES ('s','herdr_maintenance_end','{\"opened_at\":\"b\",\"until\":\"c\"}','m')")
	if sp, ok := s.Spans(context.Background(), ""); !ok || len(sp) != 2 {
		t.Fatalf("全是 TEXT 時照常讀：%v %v", sp, ok)
	}
}

func TestAnAlertReleasesItsEvaluationGuard(t *testing.T) {
	f := newFx(t)
	for _, r := range f.top("a", "b", "c") {
		f.exit(r, "pane exited", false, 0)
	}
	if len(f.pushed) != 1 || f.b.Table.m["/d\x00local"].evaluating != 0 {
		t.Fatalf("推完要放開評估保護：%d %d", len(f.pushed), f.b.Table.m["/d\x00local"].evaluating)
	}
}

func TestASweepSkipsAnUnknownRunAndKeepsGoing(t *testing.T) {
	f := newFx(t)
	var sw []Swept
	for _, r := range append([]string{"run-ghost"}, f.top("a", "b", "c")...) {
		sw = append(sw, Swept{RunID: r, Proof: ExitProof{At: f.iso(0)}})
	}
	f.b.AfterSweep(sw)
	if len(f.pushed) != 1 {
		t.Fatalf("查不到的 run 跳過、其餘照記：%v", f.pushed)
	}
}

func quietFill(tb *Table, k string, gs []Gone, quietUntil, at time.Time) {
	tb.state(k).quietUntil = quietUntil
	for _, g := range gs {
		tb.RecordAt(k, g, at)
	}
}

func TestAWaveMustNotStartAfterTheNewRecord(t *testing.T) {
	tb, k, T := NewTable(), "k", time.Unix(10000, 0)
	quietFill(tb, k, []Gone{gone("b", T.Add(-5*time.Second)), gone("c", T.Add(-4*time.Second)), gone("d", T.Add(-3*time.Second))}, T.Add(-time.Second), T.Add(-2*time.Second))
	if w := tb.RecordAt(k, gone("e", T.Add(-50*time.Second)), T); w != nil {
		t.Fatalf("新記的這筆不在波內就不推：%v", runs(w))
	}
}

func TestTheNewRecordMustBeStrictlyInsideTheWaveWindow(t *testing.T) {
	tb, k, T := NewTable(), "k", time.Unix(10000, 0)
	quietFill(tb, k, []Gone{gone("a", T.Add(-40*time.Second)), gone("b", T.Add(-39*time.Second)), gone("c", T.Add(-38*time.Second))}, T.Add(-time.Second), T.Add(-2*time.Second))
	w := tb.RecordAt(k, gone("d", T.Add(-10*time.Second)), T)
	if !slices.Equal(runs(w), []string{"run-b", "run-c", "run-d"}) {
		t.Fatalf("剛好 30 秒的不算包含：%v", runs(w))
	}
}

func TestAPendingRecheckWaitsOutTheCooldown(t *testing.T) {
	tb, k, T := NewTable(), "k", time.Unix(10000, 0)
	for _, b := range []string{"a", "b", "c"} {
		tb.RecordAt(k, gone(b, T), T)
	}
	tb.deferRecheck(k)
	tb.m[k].quietUntil = T.Add(time.Minute)
	if w, _ := tb.takePending(k, T); w != nil {
		t.Fatalf("冷卻中不重評：%v", runs(w))
	}
}

func TestARecordThatTakesOverTheRecheckClearsTheFlag(t *testing.T) {
	tb, k, T := NewTable(), "k", time.Unix(10000, 0)
	for _, b := range []string{"a", "b", "c"} {
		tb.RecordAt(k, gone(b, T), T)
	}
	tb.deferRecheck(k)
	tb.forget(k, []Gone{{RunID: "run-a"}, {RunID: "run-b"}})
	if w := tb.RecordAt(k, gone("d", T), T); w != nil || tb.m[k].recheck {
		t.Fatalf("記帳接手後旗標清掉：%v %v", runs(w), tb.m[k].recheck)
	}
}

func TestCloseNotesAreTheEarliest32(t *testing.T) {
	s, _ := newStore(t)
	for n := range 33 {
		s.exec(t, "INSERT INTO supervisor_notes (supervisor_id, kind, body, created_at) VALUES ('s','herdr_maintenance_end',?,?)",
			fmt.Sprintf(`{"opened_at":"o%02d","until":"u%02d"}`, n, n), fmt.Sprintf("c%02d", n))
	}
	sp, ok := s.Spans(context.Background(), "")
	if !ok || len(sp) != 32 || sp[0].From != "o00" || sp[31].From != "o31" {
		t.Fatalf("照 created_at 由舊到新取 32 筆：%v", sp)
	}
}

func TestNoRemainingCandidateStopsAfterOneRound(t *testing.T) {
	f := newFx(t)
	f.window = []Span{{From: f.iso(100), To: f.iso(-100)}}
	for _, r := range f.top("a", "b", "c") {
		f.exit(r, "pane exited", false, 0)
	}
	if f.rounds != 1 || slices.Contains(f.spawned, "gone burst recheck") {
		t.Fatalf("沒有剩餘候選就停：rounds=%d spawned=%v", f.rounds, f.spawned)
	}
}

func TestWhoUsesTheBotsName(t *testing.T) {
	s, _ := newStore(t)
	s.exec(t, "UPDATE bots SET name='Top Bot' WHERE id='top'")
	if w, ok := s.Who(context.Background(), "r-top"); !ok || w.Name != "Top Bot" {
		t.Fatalf("%+v", w)
	}
}

func TestTheLimitsMatchRust(t *testing.T) {
	if MaxRounds != 4 || Cooldown != 300*time.Second || MaxRecords != 256 || MaxPending != 256 {
		t.Fatal(MaxRounds, Cooldown, MaxRecords, MaxPending)
	}
}

func TestTheSameBotAtTheSameEventTimeKeepsTheFirstRun(t *testing.T) {
	tb, k, T := NewTable(), "k", time.Unix(10000, 0)
	tb.RecordAt(k, Gone{BotID: "a", RunID: "a1", Seen: T}, T)
	tb.RecordAt(k, Gone{BotID: "a", RunID: "a2", Seen: T}, T)
	if got := runs(tb.m[k].exits); !slices.Equal(got, []string{"a1"}) {
		t.Fatalf("同時間同一顆不換：%v", got)
	}
}

func TestANullReasonStillReadsTheWindow(t *testing.T) {
	s, _ := newStore(t)
	s.exec(t, "INSERT INTO herdr_maintenance (id, opened_at, until, opened_by, reason) VALUES (1,'a','z','p',NULL)")
	if sp, ok := s.Spans(context.Background(), ""); !ok || len(sp) != 1 || sp[0] != (Span{From: "a", To: "z"}) {
		t.Fatalf("reason 是 Option<String>，NULL 照常讀：%v %v", sp, ok)
	}
}
