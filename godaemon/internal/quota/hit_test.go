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
