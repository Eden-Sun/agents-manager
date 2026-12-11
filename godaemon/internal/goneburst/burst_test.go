package goneburst

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"
)

type fx struct {
	b       *Burst
	now     time.Time
	skew    time.Duration
	bots    map[string]Who
	window  []Span
	onSpans func()
	rounds  int
	pushed  [][]Gone
	spawned []string
}

const tsLayout = "2006-01-02T15:04:05.000Z"

func (f *fx) iso(secsAgo int) string { return f.now.Add(-secs(secsAgo)).UTC().Format(tsLayout) }

func newFx(t *testing.T) *fx {
	t.Helper()
	f := &fx{now: time.Date(2026, 12, 11, 6, 0, 0, 0, time.UTC), bots: map[string]Who{}}
	f.b = New(Deps{
		Who: func(_ context.Context, run string) (Who, bool) {
			w, ok := f.bots[run]
			return w, ok
		},
		Spans: func(context.Context, string) ([]Span, bool) {
			f.rounds++
			out := slices.Clone(f.window)
			if f.onSpans != nil {
				f.onSpans()
			}
			return out, true
		},
		Push: func(_ context.Context, _ string, w []Gone) error {
			f.pushed = append(f.pushed, w)
			return nil
		},
		Now: func() time.Time { return f.now.Add(f.skew) },
		Age: func(at string) time.Duration {
			ts, err := time.Parse(tsLayout, at)
			if err != nil {
				return 0
			}
			return f.now.Sub(ts)
		},
		CmpTS: strings.Compare,
		Spawn: func(name string, fn func(context.Context)) {
			f.spawned = append(f.spawned, name)
			fn(context.Background())
		},
		Sleep:   func(context.Context, time.Duration) bool { return true },
		DataDir: "/d",
	})
	return f
}

func (f *fx) mk(bot string, s int) Gone {
	return Gone{BotID: bot, Name: bot, RunID: "run-" + bot, At: f.iso(s), Seen: f.now.Add(-secs(s))}
}

func (f *fx) top(names ...string) []string {
	var runs []string
	for _, n := range names {
		f.bots["run-"+n] = Who{BotID: n, Name: n, Host: "local"}
		runs = append(runs, "run-"+n)
	}
	return runs
}

func (f *fx) exit(run, reason string, fromStopping bool, secsAgo int) {
	f.b.AfterExit(run, reason, &ExitProof{FromStopping: fromStopping, At: f.iso(secsAgo)})
}

func names(w []Gone) []string {
	var out []string
	for _, g := range w {
		if !strings.HasPrefix(g.BotID, "m") {
			out = append(out, g.BotID)
		}
	}
	slices.Sort(out)
	return out
}

func TestExitsRecordedWhileAFilteredCandidateWasWaitingAreReEvaluated(t *testing.T) {
	f, k := newFx(t), "k"
	f.window = []Span{{From: f.iso(100), To: f.iso(20)}}
	f.b.Table.RecordAt(k, f.mk("m1", 28), f.now)
	f.b.Table.RecordAt(k, f.mk("m2", 27), f.now)
	cand := f.b.Table.RecordAt(k, f.mk("m3", 26), f.now)
	if cand == nil {
		t.Fatal("維護期間的三顆也湊成候選")
	}
	for i, b := range []string{"a", "b", "c"} {
		if f.b.Table.RecordAt(k, f.mk(b, 5-i), f.now) != nil {
			t.Fatal("冷卻中")
		}
	}
	w := f.b.outsideMaintenance(context.Background(), k, "h", cand)
	if got := names(w); !slices.Equal(got, []string{"a", "b", "c"}) || len(w) != 3 {
		t.Fatalf("A–C 自己是一波：%v", w)
	}
	for _, g := range f.b.Table.m[k].exits {
		if strings.HasPrefix(g.BotID, "m") {
			t.Fatal("維護的從記帳拿掉")
		}
	}
}

func (f *fx) streamFixture(k string) []Gone {
	f.window = []Span{{From: f.iso(100), To: f.iso(57)}}
	f.b.Table.RecordAt(k, f.mk("m0-0", 59), f.now)
	f.b.Table.RecordAt(k, f.mk("m0-1", 59), f.now)
	return f.b.Table.RecordAt(k, f.mk("m0-2", 59), f.now)
}

func (f *fx) armStream(k string) {
	n := 0
	f.onSpans = func() {
		n++
		if n < MaxRounds {
			for i := range 3 {
				f.b.Table.RecordAt(k, f.mk("m"+string(rune('0'+n))+"-"+string(rune('0'+i)), 59), f.now)
			}
			return
		}
		if n == MaxRounds {
			for _, b := range []string{"a", "b", "c"} {
				f.b.Table.RecordAt(k, f.mk(b, 50), f.now)
			}
		}
	}
}

func TestAStreamOfMaintenanceExitsEndsAfterTheRoundCapAndLeavesARecheckForTheNextRecord(t *testing.T) {
	f, k := newFx(t), "k"
	cand := f.streamFixture(k)
	f.armStream(k)
	f.b.D.Spawn = func(string, func(context.Context)) {}
	if f.b.outsideMaintenance(context.Background(), k, "h", cand) != nil {
		t.Fatal("輪數用完還沒結論")
	}
	if f.rounds != MaxRounds {
		t.Fatalf("每輪一次：%d", f.rounds)
	}
	st := f.b.Table.m[k]
	if !st.recheck || !st.quietUntil.IsZero() {
		t.Fatal("留下待評估旗標、冷卻解除")
	}
	w := f.b.Table.RecordAt(k, f.mk("d", 5), f.now)
	if got := names(w); !slices.Equal(got, []string{"a", "b", "c"}) {
		t.Fatalf("旗標讓累積的 A–C 被評估：%v", got)
	}
}

func TestAnEvaluationThatOutlastsTheRetentionDoesNotLoseTheUnevaluatedExits(t *testing.T) {
	f, k := newFx(t), "/d\x00local"
	f.window = []Span{{From: f.iso(100), To: f.iso(57)}}
	f.b.Table.RecordAt(k, f.mk("m1", 59), f.now)
	f.b.Table.RecordAt(k, f.mk("m2", 59), f.now)
	cand := f.b.Table.RecordAt(k, f.mk("m3", 59), f.now)
	for _, b := range []string{"a", "b", "c"} {
		f.b.Table.RecordAt(k, f.mk(b, 25), f.now)
	}
	f.onSpans = func() { f.skew = secs(40) }
	f.b.alert(context.Background(), k, "local", cand, f.b.Table.Enter(k))
	if len(f.pushed) != 1 || !slices.Equal(names(f.pushed[0]), []string{"a", "b", "c"}) {
		t.Fatalf("A–C 沒有被保留期清掉：%v", f.pushed)
	}
}

func TestTheBackgroundRecheckAlertsEvenWhenNoFurtherExitIsRecorded(t *testing.T) {
	f, k := newFx(t), "/d\x00local"
	cand := f.streamFixture(k)
	f.armStream(k)
	f.b.alert(context.Background(), k, "local", cand, f.b.Table.Enter(k))
	if !slices.Contains(f.spawned, "gone burst recheck") {
		t.Fatal("輪數用完要排背景重評估")
	}
	if len(f.pushed) != 1 || !slices.Equal(names(f.pushed[0]), []string{"a", "b", "c"}) {
		t.Fatalf("沒有第四顆也要收到告警：%v", f.pushed)
	}
}

func TestAFilteredCandidateWithNothingElseDoesNotAlertAndFreesTheCooldown(t *testing.T) {
	f, k := newFx(t), "k"
	f.window = []Span{{From: f.iso(100), To: "2999-01-01T00:00:00.000Z"}}
	f.b.Table.RecordAt(k, f.mk("m1", 5), f.now)
	f.b.Table.RecordAt(k, f.mk("m2", 5), f.now)
	cand := f.b.Table.RecordAt(k, f.mk("m3", 5), f.now)
	if f.b.outsideMaintenance(context.Background(), k, "h", cand) != nil {
		t.Fatal("不告警")
	}
	if !f.b.Table.m[k].quietUntil.IsZero() {
		t.Fatal("冷卻解除")
	}
}

func TestAReconcileThatLosesManyAgentsPushesOneAlert(t *testing.T) {
	f := newFx(t)
	runs := f.top("a", "b", "c")
	for _, r := range runs {
		f.exit(r, "agent not found during reconcile", false, 0)
	}
	if len(f.pushed) != 1 || len(f.pushed[0]) != 3 {
		t.Fatalf("%v", f.pushed)
	}
	extra, _, _ := AlertParts("local", f.pushed[0])
	if extra["count"] != 3 || extra["host"] != "local" || extra["window_secs"] != 30 {
		t.Fatal(extra)
	}
	for _, r := range runs {
		f.exit(r, "agent not found during reconcile", false, 0)
	}
	if len(f.pushed) != 1 {
		t.Fatal("同一波不重複")
	}
}

func TestPaneExitedEventsThatEndTheRunsFirstAreCountedToo(t *testing.T) {
	f := newFx(t)
	runs := f.top("a", "b", "c")
	f.exit(runs[0], "pane exited", false, 0)
	f.exit(runs[1], "pane exited", false, 0)
	if len(f.pushed) != 0 {
		t.Fatal("兩顆不告警")
	}
	f.exit(runs[2], "workspace closed", false, 0)
	if len(f.pushed) != 1 || len(f.pushed[0]) != 3 {
		t.Fatal(f.pushed)
	}
}

func TestTheDeadPaneSweepWrapperCountsTheRunsItEnded(t *testing.T) {
	f := newFx(t)
	var swept []Swept
	for _, r := range f.top("a", "b", "c") {
		swept = append(swept, Swept{RunID: r, Proof: ExitProof{At: f.iso(0)}})
	}
	f.b.AfterSweep(swept)
	if len(f.pushed) != 1 {
		t.Fatal(f.pushed)
	}
}

func TestTheSweepWrapperDoesNotCountRunsAnotherPathOrAStopEnded(t *testing.T) {
	f := newFx(t)
	runs := f.top("a", "b", "c")
	f.b.AfterSweep([]Swept{{RunID: runs[1], Proof: ExitProof{FromStopping: true, At: f.iso(0)}}, {RunID: runs[2], Proof: ExitProof{At: f.iso(0)}}})
	if len(f.pushed) != 0 {
		t.Fatal("a 沒有證據、b 從 stopping 轉，只剩 c 一顆")
	}
}

func TestSweepExitsAreStampedWhenTheyHappenedNotWhenTheSweepReturned(t *testing.T) {
	f := newFx(t)
	var swept []Swept
	for n, r := range f.top("a", "b", "c") {
		ago := 0
		if n == 0 {
			ago = 60
		}
		swept = append(swept, Swept{RunID: r, Proof: ExitProof{At: f.iso(ago)}})
	}
	f.b.AfterSweep(swept)
	if len(f.pushed) != 0 {
		t.Fatal("一分鐘前那顆在窗外")
	}
}

func TestAStopOrRestartThatLandsBetweenTheReadAndTheExitIsNotCounted(t *testing.T) {
	f := newFx(t)
	for _, r := range f.top("a", "b", "c") {
		f.exit(r, "pane exited", true, 0)
	}
	if len(f.pushed) != 0 {
		t.Fatal("CAS 回報來源是 stopping 就不算")
	}
}

func TestStoppingRunsAndChildrenAreNotCounted(t *testing.T) {
	f := newFx(t)
	for _, r := range f.top("a", "b", "c") {
		f.exit(r, "pane exited", true, 0)
	}
	for _, r := range []string{"run-k1", "run-k2", "run-k3"} {
		f.exit(r, "pane exited", false, 0)
	}
	for _, r := range f.top("x", "y", "z") {
		f.exit(r, "restart for the claude update failed", false, 0)
	}
	if len(f.pushed) != 0 {
		t.Fatal(f.pushed)
	}
}

func TestTheSameBotComingBackAndGoingAgainIsOneBot(t *testing.T) {
	f := newFx(t)
	for i := range 3 {
		run := "run-flappy-" + string(rune('0'+i))
		f.bots[run] = Who{BotID: "flappy", Name: "flappy", Host: "local"}
		f.exit(run, "pane exited", false, 0)
	}
	f.exit(f.top("b")[0], "pane exited", false, 0)
	if len(f.pushed) != 0 {
		t.Fatal("3 次重開＋另一顆＝2 顆")
	}
}

func TestExitsDuringPlannedMaintenanceAreNotAddedToOneAfterIt(t *testing.T) {
	f := newFx(t)
	f.window = []Span{{From: f.iso(40), To: f.iso(20)}}
	for _, r := range f.top("m1", "m2", "m3") {
		f.exit(r, "agent not found during reconcile", false, 30)
	}
	after := f.top("p1", "p2", "p3")
	f.exit(after[0], "pane exited", false, 10)
	f.exit(after[1], "pane exited", false, 10)
	if len(f.pushed) != 0 {
		t.Fatal("維護期間的三顆不算")
	}
	f.exit(after[2], "pane exited", false, 10)
	if len(f.pushed) != 1 || !slices.Equal(names(f.pushed[0]), []string{"p1", "p2", "p3"}) {
		t.Fatalf("%v", f.pushed)
	}
}

func TestAWindowOpenedAndClosedAfterTheExitsDoesNotHideThem(t *testing.T) {
	f := newFx(t)
	f.window = []Span{{From: f.iso(2), To: f.iso(1)}}
	for _, r := range f.top("a", "b", "c") {
		f.exit(r, "pane exited", false, 5)
	}
	if len(f.pushed) != 1 {
		t.Fatal(f.pushed)
	}
}

func TestTheSweepWrapperDropsRunsThatCameFromStoppingEvenWhenThereAreThree(t *testing.T) {
	f := newFx(t)
	var swept []Swept
	for n, r := range f.top("a", "b", "c") {
		swept = append(swept, Swept{RunID: r, Proof: ExitProof{FromStopping: n == 0, At: f.iso(0)}})
	}
	f.b.AfterSweep(swept)
	if len(f.pushed) != 0 {
		t.Fatalf("a 從 stopping 轉的不算，只剩兩顆：%v", f.pushed)
	}
}

func TestAPushThatFailsLeavesNoCooldownSoTheNextExitRetries(t *testing.T) {
	f := newFx(t)
	fail := true
	push := f.b.D.Push
	f.b.D.Push = func(ctx context.Context, h string, w []Gone) error {
		if fail {
			fail = false
			return errors.New("db locked")
		}
		return push(ctx, h, w)
	}
	for _, r := range f.top("a", "b", "c") {
		f.exit(r, "pane exited", false, 0)
	}
	if len(f.pushed) != 0 {
		t.Fatal("第一次推失敗")
	}
	f.exit(f.top("d")[0], "pane exited", false, 0)
	if len(f.pushed) != 1 {
		t.Fatalf("推失敗要清掉冷卻，下一顆再推：%v", f.pushed)
	}
}

func TestExitsBeyondThePendingCapAreSkipped(t *testing.T) {
	f := newFx(t)
	var held []func(context.Context)
	f.b.D.Spawn = func(_ string, fn func(context.Context)) { held = append(held, fn) }
	for range MaxPending + 5 {
		f.exit("run-x", "pane exited", false, 0)
	}
	if len(held) != MaxPending {
		t.Fatalf("排隊上限 %d，實際排了 %d", MaxPending, len(held))
	}
	held[0](context.Background())
	f.exit("run-x", "pane exited", false, 0)
	if len(held) != MaxPending+1 {
		t.Fatal("做完一個要讓出名額")
	}
}

func TestUnreadableMaintenanceWindowsDoNotAlert(t *testing.T) {
	f := newFx(t)
	f.b.D.Spans = func(context.Context, string) ([]Span, bool) { return nil, false }
	for _, r := range f.top("a", "b", "c") {
		f.exit(r, "pane exited", false, 0)
	}
	if len(f.pushed) != 0 {
		t.Fatalf("讀不到維護窗口就不告警：%v", f.pushed)
	}
}
