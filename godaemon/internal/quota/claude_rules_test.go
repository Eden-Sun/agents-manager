package quota

import (
	"testing"
	"time"
)

func claudeQ(five float64, hitBucket string) Quota {
	q := codexQ("statusline", nil)
	q.FiveHour = &Window{UsedPct: five, ResetsAt: strp(stampIn(time.Hour))}
	q.SevenDay = &Window{UsedPct: 10, ResetsAt: strp(stampIn(100 * time.Hour))}
	if hitBucket != "" {
		q.LimitHit = &LimitHit{Message: "limit", Until: strp(stampIn(time.Hour)), At: NowString(), Bucket: strp(hitBucket)}
	}
	return q
}

func TestAClaudeKeyNamesItsIdentity(t *testing.T) {
	for key, want := range map[string]string{"claude": "cc0", "m4p/claude": "cc0", "claude:cc1": "cc1", "m4p/claude:cc1": "cc1"} {
		got, ok := ClaudeIdentityOfKey(key)
		check(t, ok && got == want, key+" → "+got)
	}
	for _, key := range []string{"codex", "codex:cc1", "claude:"} {
		_, ok := ClaudeIdentityOfKey(key)
		check(t, !ok, key+" is not a claude key")
	}
}

func TestReadingsAndHitsForAnIdentityWithoutAFiveHourWindowDropTheFiveHourBucket(t *testing.T) {
	e := newTestEnv(t)
	check(t, e.s.SetClaudeQuotaRules([]string{" t2500w ", ""}, nil), "first rules are a change")
	check(t, !e.s.SetClaudeQuotaRules([]string{"t2500w"}, map[string]string{" ": "x"}), "same rules after trimming are not a change")

	e.s.Set(LocalHost, "claude:t2500w", claudeQ(42, "five_hour"))
	stored := e.get(t, "claude:t2500w")
	check(t, stored.FiveHour == nil, "5h 讀數不存")
	check(t, stored.LimitHit == nil, "5h 撞限不存")
	check(t, stored.SevenDay != nil && stored.SevenDay.UsedPct == 10, "週窗照舊")

	check(t, !e.s.SeedLimitHit(LocalHost, "claude:t2500w", stampIn(2*time.Hour), "session limit", strp("five_hour")), "5h seed refused")
	hit := LimitHit{Message: "session limit", Until: strp(stampIn(2 * time.Hour)), At: NowString(), Bucket: strp("five_hour")}
	check(t, !e.s.RestoreLimitHit(LocalHost, "claude:t2500w", hit), "5h restore refused")
	check(t, e.get(t, "claude:t2500w").LimitHit == nil, "still no hit")
	check(t, e.s.SeedLimitHit(LocalHost, "claude:t2500w", stampIn(2*time.Hour), "weekly limit", strp("seven_day")), "週窗照記")

	e.s.Set(LocalHost, "claude:t2500other", claudeQ(42, ""))
	other := e.get(t, "claude:t2500other")
	check(t, other.FiveHour != nil && other.FiveHour.UsedPct == 42, "沒標記的帳號照存 5h")
}

func TestAnOldFiveHourHitIsIgnoredOnlyForFlaggedIdentities(t *testing.T) {
	e := newTestEnv(t)
	e.s.SetClaudeQuotaRules([]string{"t2500q"}, nil)
	five := &LimitHit{Bucket: strp("five_hour")}
	week := &LimitHit{Bucket: strp("seven_day")}
	check(t, e.s.IgnoresHit("claude:t2500q", five), "flagged 5h hit ignored")
	check(t, e.s.IgnoresHit("m4p/claude:t2500q", five), "every host")
	check(t, !e.s.IgnoresHit("claude:t2500q", week), "weekly hit still counts")
	check(t, !e.s.IgnoresHit("claude:t2500plain", five), "unflagged identity still blocked")
	check(t, !e.s.IgnoresHit("claude:t2500q", nil), "no hit")
	check(t, !e.s.IgnoresHit("codex:t2500q", five), "not a claude key")
}

func TestSweepClearsExistingFiveHourStateWhenTheRulesChange(t *testing.T) {
	e := newTestEnv(t)
	e.s.Set(LocalHost, "claude:t2500w", claudeQ(100, "five_hour"))
	e.s.Set(LocalHost, "claude:t2500other", claudeQ(42, ""))
	e.s.Set(LocalHost, "codex", codexQ("codex-app-server", nil))
	check(t, e.get(t, "claude:t2500w").LimitHit != nil, "before the rule the 5h hit is kept")
	before := e.emits.Load()

	e.s.SetClaudeQuotaRules([]string{"t2500w"}, nil)
	swept := e.s.SweepNoFiveHour()
	equal(t, swept, []string{"claude:t2500w"}, "swept keys")
	stored := e.get(t, "claude:t2500w")
	check(t, stored.FiveHour == nil && stored.LimitHit == nil, "設定生效時清掉既有的 5h 撞限")
	check(t, e.get(t, "claude:t2500other").FiveHour != nil, "other identity untouched")
	equal(t, e.emits.Load()-before, int64(1), "one quota_updated per swept key")

	reloaded := e.restart()
	reloaded.SetClaudeQuotaRules(nil, nil)
	e.loadCache(t, reloaded)
	q, _ := reloaded.Get("claude:t2500w")
	check(t, q.FiveHour == nil && q.LimitHit == nil, "the sweep was persisted to quota_cache")
	equal(t, e.s.SweepNoFiveHour(), []string(nil), "nothing left to sweep")
}

func TestBootAppliesTheRulesToCachedClaudeQuotas(t *testing.T) {
	e := newTestEnv(t)
	insertCacheRow(t, e, "claude:t2500boot", claudeQ(80, "five_hour"), NowString())
	s := e.restart()
	s.SetClaudeQuotaRules([]string{"t2500boot"}, nil)
	e.loadCache(t, s)
	q, ok := s.Get("claude:t2500boot")
	check(t, ok && q.FiveHour == nil && q.LimitHit == nil, "load_cache applies the claude rules")
}

func TestTheClaudePlanSurvivesStatuslineReadingsAndTheOverrideWins(t *testing.T) {
	e := newTestEnv(t)
	probed := claudeQ(30, "")
	probed.Plan = strp("Max 5x")
	e.s.Set(LocalHost, "claude:t2500plan", probed)
	e.s.Set(LocalHost, "claude:t2500plan", claudeQ(31, ""))
	stored := e.get(t, "claude:t2500plan")
	check(t, stored.Plan != nil && *stored.Plan == "Max 5x", "statusLine 沒帶方案，沿用探測讀到的")
	check(t, stored.FiveHour != nil && stored.FiveHour.UsedPct == 31, "不是 Ultra：5h 照存")

	e.s.SetClaudeQuotaRules(nil, map[string]string{"t2500over": "Ultra"})
	over := claudeQ(30, "five_hour")
	over.Plan = strp("Max 5x")
	e.s.Set(LocalHost, "claude:t2500over", over)
	stored = e.get(t, "claude:t2500over")
	check(t, stored.Plan != nil && *stored.Plan == "Ultra", "覆寫為準")
	check(t, stored.FiveHour == nil && stored.LimitHit == nil, "覆寫成 Ultra 也算沒有 5h")

	ultra := claudeQ(30, "")
	ultra.Plan = strp("Ultra")
	e.s.Set(LocalHost, "claude:t2500auto", ultra)
	check(t, e.s.NoFiveHour("claude:t2500auto"), "讀到 Ultra 自動視為沒有 5h")
	check(t, e.get(t, "claude:t2500auto").FiveHour == nil, "auto-Ultra drops 5h")

	downgraded := claudeQ(30, "")
	downgraded.Plan = strp("Max 20x")
	e.s.Set(LocalHost, "claude:t2500auto", downgraded)
	check(t, !e.s.NoFiveHour("claude:t2500auto"), "a later non-Ultra plan clears the auto flag")
}

func TestAStatuslineGuardComparesAgainstTheStrippedPreviousReading(t *testing.T) {
	e := newTestEnv(t)
	e.s.SetClaudeQuotaRules([]string{"t2500g"}, nil)
	e.s.Set(LocalHost, "claude:t2500g", claudeQ(10, ""))
	next := claudeQ(20, "")
	next.SevenDay.UsedPct = 11
	e.s.Set(LocalHost, "claude:t2500g", next)
	check(t, e.get(t, "claude:t2500g").SevenDay.UsedPct == 11, "the weekly reading is accepted")
}
