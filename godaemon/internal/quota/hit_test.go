package quota

import (
	"testing"
	"time"
)

func TestALimitHitWithoutATimeNeverExpiresOnItsOwn(t *testing.T) {
	now := clock()
	hit := LimitHit{Message: "ERROR: usage limit", At: NowString()}
	check(t, !LimitHitExpired(&hit, now), "沒有時間的撞限不自動過期")
	check(t, !LimitHitExpired(nil, now), "沒有撞限就不算過期")
}

func TestAReadingFromBeforeTheHitOnlyShortensItAndABucketlessHitIsLeftAlone(t *testing.T) {
	now := clock()
	at := now.Add(-10 * time.Minute)
	hitOf := func(bucket *string) LimitHit {
		return LimitHit{
			Message: "You've hit your session limit",
			Until:   strp(stampAt(at.Add(5 * time.Hour))),
			At:      stampAt(at),
			Bucket:  bucket,
		}
	}
	reading := codexQ("statusline", nil)
	reading.FiveHour = wnd(94, strp(stampAt(now.Add(20*time.Minute))))
	got := RecalibrateLimitHit(hitOf(strp("five_hour")), &reading)
	if got == nil {
		t.Fatal("窗在撞限之前就開了：還在擋")
	}
	equal(t, got.Until, strp(stampAt(now.Add(20*time.Minute))), "until 截短到窗的重置")
	bucketless := hitOf(nil)
	equal(t, RecalibrateLimitHit(bucketless, &reading), &bucketless, "沒有桶名就不猜")
	later := reading.Clone()
	later.FiveHour.ResetsAt = strp(stampAt(at.Add(6 * time.Hour)))
	check(t, RecalibrateLimitHit(hitOf(strp("five_hour")), &later) == nil, "窗在撞限之後才重置：清掉")
}

func TestABucketlessHitIsVoidOnceBothWindowsReopenedAfterIt(t *testing.T) {
	now := clock()
	at := now.Add(-24 * time.Hour)
	hit := LimitHit{
		Message: "You've hit your usage limit ... try again at Sep 28th",
		Until:   strp(stampAt(now.Add(24 * time.Hour))),
		At:      stampAt(at),
	}
	both := codexQ("codex-app-server", nil)
	both.FiveHour = wnd(0, strp(stampAt(now.Add(5*time.Hour))))
	both.SevenDay = wnd(0, strp(stampAt(now.Add(7*24*time.Hour))))
	check(t, RecalibrateLimitHit(hit, &both) == nil, "兩桶都在撞限後重開：作廢")

	onlyFive := both.Clone()
	onlyFive.SevenDay = wnd(100, strp(stampAt(now.Add(24*time.Hour))))
	equal(t, RecalibrateLimitHit(hit, &onlyFive), &hit, "只有 5h 重開：照擋")

	noSeven := both.Clone()
	noSeven.SevenDay = nil
	noSeven.Source = "codex-statusline"
	equal(t, RecalibrateLimitHit(hit, &noSeven), &hit, "非權威部分讀數缺 7d 不猜")
}

func TestAuthoritativeCodexHitReconciliationRequiresNewEvidenceAndTheMatchingWindow(t *testing.T) {
	hitOf := func(bucket *string) LimitHit {
		return LimitHit{Message: "limit", At: "2026-10-12T13:48:00Z", Bucket: bucket}
	}
	q := codexQ("codex-app-server", nil)
	q.UpdatedAt = "2026-10-12T13:55:00Z"
	timed := hitOf(nil)
	timed.Until = strp("2026-10-12T15:00:00Z")
	check(t, RecalibrateLimitHit(timed, &q) == nil, "new non-full windows clear an unscoped hit")
	q.FiveHour.UsedPct = 100
	none := hitOf(nil)
	check(t, RecalibrateLimitHit(none, &q) != nil, "a matching full window retains the hit")
	seven := hitOf(strp("seven_day"))
	check(t, RecalibrateLimitHit(seven, &q) == nil, "only the hit's own bucket matters")
	q.FiveHour = nil
	five := hitOf(strp("five_hour"))
	check(t, RecalibrateLimitHit(five, &q) == nil, "removed bucket clears the hit")
	q.UpdatedAt = "2026-10-12T13:40:00Z"
	check(t, RecalibrateLimitHit(none, &q) != nil, "pre-hit probe cannot release a newer hit")
	q.UpdatedAt = "2026-10-12T13:55:00Z"
	q.Source = "codex-statusline"
	check(t, RecalibrateLimitHit(none, &q) != nil, "partial statusline is not authoritative")
	q.Source = "claude-usage"
	check(t, RecalibrateLimitHit(hitOf(strp("five_hour")), &q) != nil, "Claude behavior is unchanged")
}

func TestACreditsHitIsNotReleasedByAnAuthoritativeReading(t *testing.T) {
	credits := LimitHit{Message: "You've hit your usage limit.", At: "2026-10-12T13:48:00Z"}
	q := codexQ("codex-app-server", nil)
	q.UpdatedAt = "2026-10-12T13:55:00Z"
	equal(t, RecalibrateLimitHit(credits, &q), &credits, "窗都不滿：credits 還是空的，不解除")
	q.FiveHour.ResetsAt = strp("2026-10-12T19:00:00Z")
	q.SevenDay.ResetsAt = strp("2026-10-19T14:00:00Z")
	equal(t, RecalibrateLimitHit(credits, &q), &credits, "兩個窗都重開也不是 credits 回來的證據")
}

func TestAnAgyWeeklyHitSurvivesTheFiveHourRenewalAndClearsOnTheWeeklyRenewal(t *testing.T) {
	now := clock()
	at := now.Add(-2 * time.Hour)
	hit := LimitHit{
		Message: "Individual quota reached. Please upgrade your subscription to increase your limits. Resets in 10h30m31s.",
		Until:   strp(stampAt(at.Add(10*time.Hour + 30*time.Minute + 31*time.Second))),
		At:      stampAt(at),
		Bucket:  strp(AgyGeminiWeeklyBucket),
	}
	fresh := plainQuota(
		winAt(9, at.Add(5*time.Hour)),
		winAt(99.9, at.Add(7*24*time.Hour-time.Hour)),
		nil,
	)
	fresh.Source = "agy-usage"
	got := RecalibrateLimitHit(hit, &fresh)
	if got == nil {
		t.Fatal("5 小時窗換新不可清掉週撞限")
	}
	equal(t, got.Until, hit.Until, "週撞限不可被 5 小時窗的重置改早")
	renewed := fresh.Clone()
	renewed.SevenDay = winAt(0, at.Add(2*7*24*time.Hour))
	check(t, RecalibrateLimitHit(hit, &renewed) == nil, "7 天窗真的回來才放行")
	early := fresh.Clone()
	early.SevenDay = winAt(99.9, at.Add(8*time.Hour))
	got = RecalibrateLimitHit(hit, &early)
	if got == nil || got.Until == nil || *got.Until != stampAt(at.Add(8*time.Hour)) {
		t.Fatalf("同窗探測到的重置可以把恢復時間改早：%+v", got)
	}
	gptHit := hit
	gptHit.Bucket = strp(AgyClaudeGPTWeeklyBucket)
	gptFresh := plainQuota(nil, nil, nil)
	gptFresh.Source = "agy-usage"
	gptFresh.ClaudeGPTFiveHour = winAt(34, at.Add(5*time.Hour))
	gptFresh.ClaudeGPTWeekly = winAt(99, at.Add(7*24*time.Hour-time.Hour))
	got = RecalibrateLimitHit(gptHit, &gptFresh)
	if got == nil {
		t.Fatal("Claude/GPT 5 小時窗換新不可清掉該池週撞限")
	}
	equal(t, got.Until, gptHit.Until, "Claude/GPT 週撞限不可被 5 小時改早")
	gptFresh.ClaudeGPTWeekly = winAt(0, at.Add(2*7*24*time.Hour))
	check(t, RecalibrateLimitHit(gptHit, &gptFresh) == nil, "Claude/GPT 週窗回來才放行")
}

func TestAnOldAgyHitWithoutTheWeeklyMarkStillLoadsAsTheFiveHourBucket(t *testing.T) {
	now := clock()
	at := now.Add(-2 * time.Hour)
	hit := LimitHit{
		Message: "Individual quota reached. Resets in 3h.",
		Until:   strp(stampAt(at.Add(3 * time.Hour))),
		At:      stampAt(at),
		Bucket:  strp(AgyGeminiBucket),
	}
	fresh := plainQuota(winAt(9, at.Add(5*time.Hour)), winAt(99.9, at.Add(7*24*time.Hour)), nil)
	fresh.Source = "agy-usage"
	check(t, RecalibrateLimitHit(hit, &fresh) == nil, "舊記錄沒有週標記：照舊當 5 小時窗，窗換新就放行")
}

func TestAWeeklyAgyHitSurvivesARestartThroughTheCache(t *testing.T) {
	e := newTestEnv(t)
	now := clock()
	at := now.Add(-2 * time.Hour)
	q := plainQuota(winAt(9, now.Add(3*time.Hour)), winAt(99.9, now.Add(6*24*time.Hour)), nil)
	q.Source = "agy-usage"
	q.LimitHit = &LimitHit{
		Message: "Individual quota reached. Resets in 10h30m31s.",
		Until:   strp(stampAt(at.Add(10*time.Hour + 30*time.Minute + 31*time.Second))),
		At:      stampAt(at),
		Bucket:  strp(AgyGeminiWeeklyBucket),
	}
	e.s.Set("local", "agy", q)
	e.s = e.restart()
	e.loadCache(t, e.s)
	got := e.get(t, QuotaKey("local", "agy"))
	if got.LimitHit == nil || got.LimitHit.Bucket == nil || *got.LimitHit.Bucket != AgyGeminiWeeklyBucket {
		t.Fatalf("重啟後週撞限應還在：%+v", got.LimitHit)
	}
	equal(t, got.LimitHit.Until, q.LimitHit.Until, "重啟後恢復時間不變")
}
