package quota

import (
	"fmt"
	"testing"
	"time"
)

func grokReading(updated string, five, seven *float64, sevenResets *string) Quota {
	q := Quota{
		Plan:      strp("SuperGrok"),
		UpdatedAt: updated,
		Source:    "grok-usage",
		Host:      LocalHost,
	}
	if five != nil {
		q.FiveHour = &Window{UsedPct: *five}
	}
	if seven != nil {
		q.SevenDay = &Window{UsedPct: *seven, ResetsAt: sevenResets}
	}
	return q
}

func TestALaterNonCriticalGrokReadingClearsAHitWhoseWindowOpenedBeforeIt(t *testing.T) {
	hit := LimitHit{
		Message: "weekly limit",
		Until:   strp("2026-10-26T23:42:00Z"),
		At:      "2026-10-20T00:17:11Z",
		Bucket:  sp("seven_day"),
	}
	reading := grokReading("2026-10-22T15:31:00Z", nil, ptrF(55), strp("2026-10-26T23:42:00Z"))
	now := utc(t, "2026-10-22T15:35:00Z")
	check(t, GrokReadingClearsHit(&hit, &reading, now), "讀數晚於撞限、非 critical：清除")
	oldRule := reading.Clone()
	oldRule.Source = "agy-usage"
	equal(t, RecalibrateLimitHit(hit, &oldRule), &hit, "舊規則不清")

	early := reading.Clone()
	early.UpdatedAt = "2026-10-19T23:50:00Z"
	check(t, !GrokReadingClearsHit(&hit, &early, utc(t, "2026-10-19T23:55:00Z")), "讀數早於撞限：不清")
	same := reading.Clone()
	same.UpdatedAt = hit.At
	check(t, !GrokReadingClearsHit(&hit, &same, utc(t, "2026-10-20T00:20:00Z")), "讀數時間等於撞限：不是嚴格晚於，不清")

	check(t, !GrokReadingClearsHit(&hit, &reading, utc(t, "2026-10-22T16:02:00Z")), "stale（讀數超過 30 分鐘沒更新）：不清")

	otherBucket := hit
	otherBucket.Bucket = sp("five_hour")
	check(t, !GrokReadingClearsHit(&otherBucket, &reading, now), "別的 bucket：讀數裡沒有 five_hour 窗，不清")
	withFive := grokReading("2026-10-22T15:31:00Z", ptrF(10), ptrF(99), strp("2026-10-26T23:42:00Z"))
	check(t, GrokReadingClearsHit(&otherBucket, &withFive, now), "對照：five_hour 窗存在且非 critical 才清")
	check(t, !GrokReadingClearsHit(&hit, &withFive, now), "別的桶沒見底不能替 seven_day 作證（seven_day 99%）")

	critical := grokReading("2026-10-22T15:31:00Z", nil, ptrF(98), strp("2026-10-26T23:42:00Z"))
	check(t, !GrokReadingClearsHit(&hit, &critical, now), "讀數是 critical：不清")

	for _, bucket := range []string{"", "fable", "opus", "sonnet"} {
		h := hit
		h.Bucket = nil
		if bucket != "" {
			h.Bucket = sp(bucket)
		}
		check(t, !GrokReadingClearsHit(&h, &reading, now), bucket+"：沒有可對的窗，不清")
	}
	otherSource := reading.Clone()
	otherSource.Source = "claude-usage"
	check(t, !GrokReadingClearsHit(&hit, &otherSource, now), "不是 grok-usage：不清")
	badReading := reading.Clone()
	badReading.UpdatedAt = "not-a-time"
	check(t, !GrokReadingClearsHit(&hit, &badReading, now), "讀數時間解不開：不清")
	badAt := hit
	badAt.At = "not-a-time"
	check(t, !GrokReadingClearsHit(&badAt, &reading, now), "撞限時間解不開：不清")
}

func TestTheGrokPercentageClearTableIsBoundedAndExpiresPerBucket(t *testing.T) {
	t0 := utc(t, "2026-10-23T00:00:00Z")
	hitAt := func(at time.Time, bucket string) *LimitHit {
		return &LimitHit{
			Message: "You hit your limit.",
			Until:   strp(stampAt(at.Add(5 * time.Hour))),
			At:      stampAt(at),
			Bucket:  sp(bucket),
		}
	}
	marks := map[string]*GrokPctClear{}
	check(t, GrokPctClearAllowed(marks, "a", hitAt(t0, "five_hour"), t0), "沒有紀錄：准")
	NoteGrokPctClear(marks, "a", hitAt(t0, "five_hour"), t0)
	rehit := hitAt(t0.Add(time.Minute), "five_hour")
	almost := t0.Add(FiveHourLen - time.Second)
	check(t, !GrokPctClearAllowed(marks, "a", rehit, almost), "5 小時內重撞：不准")
	equal(t, marks["a"].Rehits, uint32(1), "重撞次數")
	check(t, GrokPctClearAllowed(marks, "a", rehit, t0.Add(FiveHourLen)), "滿 5 小時：作廢")
	_, present := marks["a"]
	check(t, !present, "作廢的紀錄刪掉")
	NoteGrokPctClear(marks, "a", hitAt(t0, "five_hour"), t0)
	check(t, GrokPctClearAllowed(marks, "a", hitAt(t0.Add(-time.Minute), "five_hour"), t0), "早於上次清掉的撞限（重啟後種回的舊撞限）不是重撞：准")
	bad := *rehit
	bad.At = "not-a-time"
	check(t, !GrokPctClearAllowed(marks, "a", &bad, t0), "撞限時間解不開：不准")

	full := map[string]*GrokPctClear{}
	for i := 0; i < GrokPctClearsMax; i++ {
		NoteGrokPctClear(full, fmt.Sprintf("k%d", i), hitAt(t0, "seven_day"), t0)
	}
	equal(t, len(full), GrokPctClearsMax, "表滿")
	check(t, !GrokPctClearAllowed(full, "new", hitAt(t0, "seven_day"), t0), "表滿：沒有紀錄的 key 保守不准")
	NoteGrokPctClear(full, "new", hitAt(t0, "seven_day"), t0)
	equal(t, len(full), GrokPctClearsMax, "表滿：不新增")
	later := t0.Add(SevenDayLen)
	check(t, GrokPctClearAllowed(full, "k0", hitAt(later, "seven_day"), later), "已有紀錄的 key 過了窗長照常判斷")
	equal(t, len(full), GrokPctClearsMax-1, "過期的紀錄被清掉")
}

func TestAFullGrokPercentageClearTableEvictsExpiredEntriesBeforeRefusing(t *testing.T) {
	t0 := utc(t, "2026-10-23T00:00:00Z")
	hitU := func(at, until time.Time) *LimitHit {
		return &LimitHit{
			Message: "You hit your weekly limit.",
			Until:   strp(stampAt(until)),
			At:      stampAt(at),
			Bucket:  sp("seven_day"),
		}
	}
	fill := func(until time.Time) map[string]*GrokPctClear {
		marks := map[string]*GrokPctClear{}
		for i := 0; i < GrokPctClearsMax; i++ {
			NoteGrokPctClear(marks, fmt.Sprintf("k%d", i), hitU(t0.Add(-time.Hour), until), t0)
		}
		equal(t, len(marks), GrokPctClearsMax, "前提：表滿")
		return marks
	}
	now := t0.Add(24 * time.Hour)
	fresh := hitU(now.Add(-10*time.Minute), now.Add(3*24*time.Hour))

	valid := fill(t0.Add(5 * 24 * time.Hour))
	check(t, !GrokPctClearAllowed(valid, "new", fresh, now), "全部有效：保守不清")
	NoteGrokPctClear(valid, "new", fresh, now)
	equal(t, len(valid), GrokPctClearsMax, "全部有效：不新增")
	_, present := valid["new"]
	check(t, !present, "全部有效：新的 key 不登記")

	untilPassed := fill(t0.Add(12 * time.Hour))
	check(t, GrokPctClearAllowed(untilPassed, "new", fresh, now), "until 都到期：清掉後准")
	equal(t, len(untilPassed), 0, "作廢的紀錄都清掉了")
	NoteGrokPctClear(untilPassed, "new", fresh, now)
	if m := untilPassed["new"]; m == nil || !m.ClearedAt.Equal(now) || m.Rehits != 0 {
		t.Errorf("新的 key 登記進去：%+v", m)
	}

	windowPassed := fill(t0.Add(30 * 24 * time.Hour))
	later := t0.Add(SevenDayLen)
	NoteGrokPctClear(windowPassed, "new", fresh, later)
	equal(t, len(windowPassed), 1, "過了窗長的都清掉，新的 key 登記進去")
	_, present = windowPassed["new"]
	check(t, present, "新的 key 登記進去")

	windowPassed = fill(t0.Add(30 * 24 * time.Hour))
	check(t, GrokPctClearAllowed(windowPassed, "new", fresh, later), "過了窗長：清掉後准")
}
