package goneburst

import (
	"fmt"
	"testing"
	"time"
)

func gone(bot string, at time.Time) Gone {
	return Gone{BotID: bot, Name: bot, RunID: "run-" + bot, Seen: at}
}

func secs(s int) time.Duration { return time.Duration(s) * time.Second }

func TestIndividualExitsDoNotAlertAndTheThirdDistinctBotDoesOnce(t *testing.T) {
	tb, k, t0 := NewTable(), "k", time.Unix(1000, 0)
	if tb.RecordAt(k, gone("a", t0), t0) != nil || tb.RecordAt(k, gone("b", t0), t0) != nil {
		t.Fatal("單顆不告警")
	}
	if w := tb.RecordAt(k, gone("c", t0), t0); len(w) != 3 {
		t.Fatalf("第三顆：%v", w)
	}
	if tb.RecordAt(k, gone("d", t0), t0) != nil {
		t.Fatal("同一窗口不重複")
	}
	if tb.RecordAt(k, gone("e", t0.Add(secs(5))), t0.Add(secs(5))) != nil {
		t.Fatal("冷卻中")
	}
}

func TestTheSameBotGoneAgainCountsOnce(t *testing.T) {
	tb, k, t0 := NewTable(), "k", time.Unix(1000, 0)
	for range 5 {
		if tb.RecordAt(k, gone("a", t0), t0) != nil {
			t.Fatal("a 重開")
		}
	}
	if tb.RecordAt(k, gone("b", t0), t0) != nil {
		t.Fatal("a 五次＋b＝2 顆")
	}
	if w := tb.RecordAt(k, gone("c", t0), t0); len(w) != 3 {
		t.Fatal(w)
	}
}

func TestExitsOlderThanTheWindowAreForgotten(t *testing.T) {
	tb, k, t0 := NewTable(), "k", time.Unix(1000, 0)
	tb.RecordAt(k, gone("a", t0), t0)
	tb.RecordAt(k, gone("b", t0), t0)
	later := t0.Add(Window + secs(1))
	if tb.RecordAt(k, gone("c", later), later) != nil {
		t.Fatal("a、b 已在窗外")
	}
}

func TestExitsAt0_14And28SecondsAreOneWaveEvenWhenConfirmedLate(t *testing.T) {
	tb, k, t0 := NewTable(), "k", time.Unix(1000, 0)
	at := func(s int) time.Time { return t0.Add(secs(s)) }
	tb.RecordAt(k, gone("a", at(0)), at(3))
	tb.RecordAt(k, gone("b", at(14)), at(17))
	if w := tb.RecordAt(k, gone("c", at(28)), at(31)); len(w) != 3 {
		t.Fatal("28 秒內三顆", w)
	}
}

func TestExitsMoreThanAWindowApartByEventTimeAreNotOneWave(t *testing.T) {
	tb, k, t0 := NewTable(), "k", time.Unix(1000, 0)
	at := func(s int) time.Time { return t0.Add(secs(s)) }
	tb.RecordAt(k, gone("a", at(0)), at(3))
	tb.RecordAt(k, gone("b", at(14)), at(17))
	if tb.RecordAt(k, gone("c", at(31)), at(34)) != nil {
		t.Fatal("a 與 c 相隔 31 秒")
	}
}

func TestTheEvaluationGuardIsTakenWithTheWaveSoAnotherRecordCannotExpireIt(t *testing.T) {
	t0 := time.Unix(1000, 0)
	mk := func(bot string, s int) Gone {
		return Gone{BotID: bot, Name: bot, RunID: "run-" + bot, Seen: t0.Add(-secs(s))}
	}
	later := t0.Add(secs(40))
	remaining := func(tb *Table, k string) int {
		n := 0
		for _, g := range tb.m[k].exits {
			if g.BotID == "a" || g.BotID == "b" || g.BotID == "c" {
				n++
			}
		}
		return n
	}
	tb, k := NewTable(), "pending"
	for _, b := range []string{"a", "b", "c"} {
		tb.RecordAt(k, mk(b, 25), t0)
	}
	tb.m[k].recheck, tb.m[k].quietUntil = true, time.Time{}
	wave, guard := tb.takePending(k, t0)
	if len(wave) != 3 {
		t.Fatal("待辦領得到")
	}
	tb.RecordAt(k, mk("x", 0), later)
	if remaining(tb, k) != 3 {
		t.Fatal("領取當下就有保護")
	}
	guard.Release()

	k = "record"
	tb.RecordAt(k, mk("a", 25), t0)
	tb.RecordAt(k, mk("b", 25), t0)
	wave, guard = tb.RecordGuarded(k, mk("c", 25), t0)
	if len(wave) != 3 {
		t.Fatal("第三顆")
	}
	tb.RecordAt(k, mk("y", 0), later)
	if remaining(tb, k) != 3 {
		t.Fatal("RecordGuarded 的保護在同一把鎖內成立")
	}
	guard.Release()
	tb.RecordAt(k, mk("z", 0), later.Add(secs(1)))
	if remaining(tb, k) != 0 {
		t.Fatal("保護放開之後照保留期清")
	}
}

func TestHostsAreCountedApartAndCooldownEnds(t *testing.T) {
	tb, t0 := NewTable(), time.Unix(1000, 0)
	tb.RecordAt("h1", gone("a", t0), t0)
	tb.RecordAt("h1", gone("b", t0), t0)
	if tb.RecordAt("h2", gone("c", t0), t0) != nil {
		t.Fatal("跨 host 不合併")
	}
	if tb.RecordAt("h1", gone("c", t0), t0) == nil {
		t.Fatal("h1 第三顆")
	}
	much := t0.Add(Cooldown + secs(1))
	for _, b := range []string{"x", "y"} {
		if tb.RecordAt("h1", gone(b, much), much) != nil {
			t.Fatal(b)
		}
	}
	if tb.RecordAt("h1", gone("z", much), much) == nil {
		t.Fatal("冷卻過後下一波可以再推")
	}
}

func TestTheRecordListIsCapped(t *testing.T) {
	tb, k, t0 := NewTable(), "k", time.Unix(1000, 0)
	tb.RecordAt(k, gone("first", t0), t0)
	for n := range MaxRecords + 10 {
		tb.RecordAt(k, gone(fmt.Sprintf("b%d", n), t0), t0)
	}
	if len(tb.m[k].exits) > MaxRecords {
		t.Fatal(len(tb.m[k].exits))
	}
}

func TestAWaveMustIncludeTheExitJustRecorded(t *testing.T) {
	tb, k, t0 := NewTable(), "k", time.Unix(1000, 0)
	ev := tb.Enter(k)
	defer ev.Release()
	for _, b := range []string{"a", "b", "c"} {
		tb.RecordAt(k, gone(b, t0), t0)
	}
	late := t0.Add(Cooldown + secs(1))
	if w := tb.RecordAt(k, gone("d", late), late); w != nil {
		t.Fatalf("冷卻後新來的一顆跟舊的那波不在同一窗口，不能借舊的那波告警：%v", w)
	}
}

func TestAnExitAlreadyOlderThanTheRetentionIsIgnored(t *testing.T) {
	tb, k, now := NewTable(), "k", time.Unix(10000, 0)
	ev := tb.Enter(k)
	defer ev.Release()
	if tb.RecordAt(k, gone("a", now.Add(-secs(61))), now) != nil {
		t.Fatal("太舊")
	}
	tb.RecordAt(k, gone("b", now.Add(-secs(50))), now)
	if w := tb.RecordAt(k, gone("c", now.Add(-secs(45))), now); w != nil {
		t.Fatalf("超過保留期才報上來的那顆不能湊成一波：%v", w)
	}
}

func TestARecheckIsScheduledOnceAndOnlyAPendingRecheckIsTaken(t *testing.T) {
	tb, k, t0 := NewTable(), "k", time.Unix(1000, 0)
	if tb.deferRecheck(k) {
		t.Fatal("沒有這個 host 的紀錄就不排")
	}
	for _, b := range []string{"a", "b", "c"} {
		tb.RecordAt(k, gone(b, t0), t0)
	}
	tb.clearQuiet(k)
	if w, _ := tb.takePending(k, t0); w != nil {
		t.Fatal("沒有待重查就不拿")
	}
	if !tb.deferRecheck(k) || tb.deferRecheck(k) {
		t.Fatal("同一個 host 只排一次重查")
	}
	w, ev := tb.takePending(k, t0)
	if len(w) != 3 || ev == nil {
		t.Fatalf("待重查的那波：%v", w)
	}
	ev.Release()
	if !tb.deferRecheck(k) {
		t.Fatal("拿過之後可以再排")
	}
}
