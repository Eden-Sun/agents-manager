package quota

import (
	"encoding/json"
	"testing"
	"time"
)

func TestLowFollowsThePaceUntilTheReset(t *testing.T) {
	now := utc(t, "2026-10-14T16:30:00Z")
	week := SevenDayLen
	check(t, !wnd(84, strp("2026-10-15T03:00:00Z")).LowPaced(week, now), "剩 16%、只剩 6% 的時間：用不完")
	check(t, wnd(84, strp("2026-10-18T00:00:00Z")).LowPaced(week, now), "剩 16%、還有一半時間：偏低")
	check(t, !wnd(50, strp("2026-10-18T00:00:00Z")).LowPaced(week, now), "高於 30% 一律不黃")
	check(t, wnd(97, strp("2026-10-14T17:00:00Z")).LowPaced(week, now), "見底不看速度")
	check(t, wnd(84, nil).LowPaced(week, now), "不知道重置時間：照門檻")
	check(t, !wnd(80, strp("2026-10-14T17:00:00Z")).LowPaced(FiveHourLen, now), "5h 剩 20%、30 分後重置（10% 的時間）")

	q := Quota{SevenDay: wnd(84, strp("2026-10-15T03:00:00Z")), Host: LocalHost}
	raw, err := json.Marshal(q)
	if err != nil {
		t.Fatal(err)
	}
	var v map[string]any
	if err := json.Unmarshal(raw, &v); err != nil {
		t.Fatal(err)
	}
	soon := stampIn(10 * time.Hour)
	q2 := q
	q2.SevenDay = wnd(84, strp(soon))
	raw2, err := json.Marshal(q2)
	if err != nil {
		t.Fatal(err)
	}
	var v2 map[string]any
	if err := json.Unmarshal(raw2, &v2); err != nil {
		t.Fatal(err)
	}
	sevenDay := v2["seven_day"].(map[string]any)
	equal(t, sevenDay["low"], false, string(raw2))
	equal(t, sevenDay["critical"], false, "critical")
	check(t, v["five_hour"] == nil, "five_hour 沒有窗時應為 null")
}

func TestAWindowIsExhaustedOnlyWhileItsWindowIsStillOpen(t *testing.T) {
	now := utc(t, "2026-09-13T12:00:00Z")
	check(t, wnd(100, strp("2026-09-13T15:00:00Z")).ExhaustedAt(now), "見底、窗還沒到 → 用盡")
	check(t, !wnd(100, strp("2026-09-13T10:00:00Z")).ExhaustedAt(now), "見底但窗兩小時前就重置了 → 不算用盡")
	check(t, !wnd(10, strp("2026-09-13T15:00:00Z")).ExhaustedAt(now), "沒見底就不是用盡")
	check(t, !wnd(100, strp("not-a-timestamp")).ExhaustedAt(now), "壞掉的時間戳不該把身份永久排除")
	check(t, wnd(100, nil).ExhaustedAt(now), "沒有重置時間就無從判斷，保守繼續擋")
	check(t, wnd(100, strp("not-a-timestamp")).ResetPassed(now), "解不開的重置時間視為已過")
	check(t, !wnd(100, nil).ResetPassed(now), "沒有重置時間不算已過")
}

func TestAnUnparseableObservationTimeCountsAsExpiredNotFresh(t *testing.T) {
	now := clock()
	mk := func(observed *string, updated string) Quota {
		return Quota{
			FiveHour:  &Window{UsedPct: 100, ObservedAt: observed},
			UpdatedAt: updated,
			Source:    "test",
			Host:      LocalHost,
		}
	}
	fresh := stampAt(now)
	q := mk(strp(fresh), fresh)
	check(t, q.Exhausted(FiveHour, now), "新鮮的觀測時間：用盡")
	q = mk(strp("garbage"), fresh)
	check(t, q.Exhausted(FiveHour, now), "觀測時間解不開、更新時間新鮮：照舊用盡")
	q = mk(strp("garbage"), "also-garbage")
	check(t, !q.Exhausted(FiveHour, now), "兩個時間戳都解不開：不算用盡")
	q = mk(nil, "also-garbage")
	check(t, !q.Exhausted(FiveHour, now), "沒有觀測時間、更新時間也解不開：不算用盡")
}

func TestAReadingObservedBeforeTheResetStillCountsAsReset(t *testing.T) {
	now := utc(t, "2026-09-13T12:00:00Z")
	w := func(observed *string) *Window {
		return &Window{UsedPct: 100, ResetsAt: strp("2026-09-13T10:00:00Z"), ObservedAt: observed}
	}
	check(t, w(strp("2026-09-13T09:00:00Z")).ResetPassed(now), "觀測時間早於重置：已重置")
	check(t, !w(strp("2026-09-13T09:00:00Z")).ExhaustedAt(now), "觀測早於重置：不用盡")
	check(t, w(strp("2026-09-13T10:00:00Z")).ResetPassed(now), "觀測等於重置：已重置")
	check(t, !w(strp("2026-09-13T11:00:00Z")).ResetPassed(now), "觀測晚於重置：不算已重置")
	check(t, w(strp("2026-09-13T11:00:00Z")).ExhaustedAt(now), "觀測晚於重置：用盡")
	check(t, w(nil).ResetPassed(now), "沒有觀測時間：已重置")
	check(t, !w(nil).ExhaustedAt(now), "沒有觀測時間：不用盡")
	future := &Window{UsedPct: 100, ResetsAt: strp("2026-09-13T15:00:00Z"), ObservedAt: strp("2026-09-13T11:00:00Z")}
	check(t, !future.ResetPassed(now), "重置在未來：未過")
	check(t, future.ExhaustedAt(now), "重置在未來：用盡")
}

func TestAReadingOlderThanItsWindowStopsCountingAsExhausted(t *testing.T) {
	now := clock()
	mk := func(age time.Duration, resets *string) Quota {
		return Quota{
			FiveHour:  wnd(100, resets),
			SevenDay:  wnd(10, nil),
			UpdatedAt: stampAt(now.Add(-age)),
			Source:    "test",
			Host:      LocalHost,
		}
	}
	q := mk(time.Hour, nil)
	check(t, q.Exhausted(FiveHour, now), "1 小時前的讀數還算數")
	q = mk(6*time.Hour, nil)
	check(t, !q.Exhausted(FiveHour, now), "6 小時前＋沒有重置時間 → 必定跨過一次重置")
	check(t, q.UsableWindow(FiveHour, now) == nil, "6 小時前的窗不可用")
	q = mk(time.Hour, nil)
	check(t, q.UsableWindow(FiveHour, now) != nil, "1 小時前的窗可用")

	future := stampAt(now.Add(2 * time.Hour))
	q = mk(6*time.Hour, &future)
	check(t, q.Exhausted(FiveHour, now), "有重置時間就交給 ResetPassed 判")
}

func TestTheWindowLengthFollowsTheBucket(t *testing.T) {
	now := clock()
	full := func() *Window { return &Window{UsedPct: 100} }
	q := Quota{
		FiveHour:  full(),
		SevenDay:  full(),
		Fable:     full(),
		UpdatedAt: stampAt(now.Add(-6 * time.Hour)),
		Source:    "test",
		Host:      LocalHost,
	}
	check(t, !q.Exhausted(FiveHour, now), "6 小時 > 5 小時窗")
	check(t, q.Exhausted(SevenDay, now), "6 小時 < 7 天窗")
	check(t, q.Exhausted(Fable, now), "Fable 跟 7d 同一個週期")
	equal(t, FiveHour.Len(), FiveHourLen, "5h 桶窗長")
	equal(t, SevenDay.Len(), SevenDayLen, "7d 桶窗長")
	equal(t, Fable.Len(), SevenDayLen, "Fable 桶窗長")
}

func TestAReadingWithNoUsableTimestampStopsCountingAsExhausted(t *testing.T) {
	now := clock()
	q := codexQ("test", nil)
	q.UpdatedAt = "not-a-timestamp"
	q.FiveHour = wnd(100, nil)
	check(t, !q.Exhausted(FiveHour, now), "說不出年齡的讀數不可以永久算用盡")
	q.UpdatedAt = NowString()
	check(t, q.Exhausted(FiveHour, now), "年齡說得出來、又在窗長內 → 照舊算用盡")
}
