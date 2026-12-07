package quota

import (
	"encoding/json"
	"strings"
	"testing"
)

func mustQuota(t *testing.T, r any) Quota {
	t.Helper()
	q := QuotaFromCodex(r)
	if q == nil {
		t.Fatal("expected a reading")
	}
	return *q
}

func TestCodexRateLimitsMapByWindow(t *testing.T) {
	r := jsonValue(t, `{"rateLimits": {
		"primary": {"usedPercent": 0, "windowDurationMins": 300, "resetsAt": 1788650185},
		"secondary": {"usedPercent": 18, "windowDurationMins": 10080, "resetsAt": 1789179340},
		"planType": "plus"
	}}`)
	q := mustQuota(t, r)
	equal(t, q.FiveHour.UsedPct, 0.0, "5h 窗")
	equal(t, q.SevenDay.UsedPct, 18.0, "7d 窗")
	check(t, strings.HasPrefix(*q.SevenDay.ResetsAt, "2026-"), "7d 重置時間")
	equal(t, *q.Plan, "plus", "方案")
	equal(t, q.Source, "codex-app-server", "來源")
}

func TestCodexResetCreditsAreReadWithTheWindows(t *testing.T) {
	r := jsonValue(t, `{
		"rateLimits": {
			"primary": {"usedPercent": 100, "windowDurationMins": 300, "resetsAt": 1789074446},
			"secondary": {"usedPercent": 100, "windowDurationMins": 10080, "resetsAt": 1789450308},
			"planType": "plus"
		},
		"rateLimitResetCredits": {
			"availableCount": 1,
			"credits": [
				{"status": "used", "title": "已經用掉的那張", "expiresAt": 1791173488},
				{"status": "available", "title": "Full reset (Weekly + 5 hr)", "expiresAt": 1791173488}
			]
		}
	}`)
	c := mustQuota(t, r).ResetCredits
	if c == nil {
		t.Fatal("expected reset credits")
	}
	equal(t, c.Available, int64(1), "可用張數")
	equal(t, *c.Title, "Full reset (Weekly + 5 hr)", "標題")
	check(t, strings.HasPrefix(*c.ExpiresAt, "2026-"), "到期時間")
}

func TestCodexResetCreditsListEachCreditAndPickTheEarliestExpiry(t *testing.T) {
	r := jsonValue(t, `{
		"rateLimits": {"primary": {"usedPercent": 3, "windowDurationMins": 300}},
		"rateLimitResetCredits": {
			"availableCount": 3,
			"credits": [
				{"id": "late", "status": "available", "title": "Late", "grantedAt": 1790000000, "expiresAt": 1793000000},
				{"id": "used", "status": "used", "title": "Used", "expiresAt": 1780000000},
				{"id": "early", "status": "redeeming", "title": "Early", "grantedAt": 1789000000, "expiresAt": 1791000000},
				{"id": "noexp", "status": "available", "title": "NoExp"},
				{"id": "expired", "status": "expired", "expiresAt": 1700000000}
			]
		}
	}`)
	c := mustQuota(t, r).ResetCredits
	if c == nil || len(c.Credits) != 3 {
		t.Fatalf("expected three listed credits, got %+v", c)
	}
	equal(t, c.Available, int64(3), "可用張數")
	ids := []string{c.Credits[0].ID, c.Credits[1].ID, c.Credits[2].ID}
	equal(t, ids, []string{"early", "late", "noexp"}, "used／expired 不收，依到期由早到晚、沒到期日的排最後")
	equal(t, *c.Title, "Early", "標題取最早到期那張")
	equal(t, c.ExpiresAt, c.Credits[0].ExpiresAt, "到期時間取最早到期那張")
	equal(t, c.Credits[0].Status, "redeeming", "redeeming 那張")
	check(t, strings.HasPrefix(*c.Credits[0].GrantedAt, "2026-"), "granted_at")
	check(t, c.Credits[2].ExpiresAt == nil, "沒到期日的那張")
}

func TestResetCreditsWithoutACreditsFieldStillDeserialize(t *testing.T) {
	var c ResetCredits
	if err := json.Unmarshal([]byte(`{"available": 1, "title": "x", "expires_at": null}`), &c); err != nil {
		t.Fatal(err)
	}
	check(t, len(c.Credits) == 0, "沒有 credits 欄位時應為空")
}

func TestNoResetCreditsFieldMeansNone(t *testing.T) {
	r := jsonValue(t, `{"rateLimits": {"primary": {"usedPercent": 3, "windowDurationMins": 300}}}`)
	check(t, mustQuota(t, r).ResetCredits == nil, "沒有 rateLimitResetCredits 就是 nil")
}

func TestCodexPayloadWithoutAUsableWindowIsNotAReading(t *testing.T) {
	for _, raw := range []string{
		`{"rateLimits": {}}`,
		`{"rateLimits": {"primary": null, "secondary": null, "planType": "plus"}}`,
		`{"rateLimits": {"primary": {"windowDurationMins": 300}}}`,
	} {
		check(t, QuotaFromCodex(jsonValue(t, raw)) == nil, "不是完整讀數："+raw)
	}
	week := mustQuota(t, jsonValue(t, `{"rateLimits": {"primary": {"usedPercent": 0, "windowDurationMins": 10080}}}`))
	check(t, week.FiveHour == nil, "只有週窗的方案沒有 5h 窗")
	equal(t, week.SevenDay.UsedPct, 0.0, "週窗仍是完整讀數")
}

func TestAStatusLineWithoutNumbersIsNotAReading(t *testing.T) {
	check(t, QuotaFromCodexStatus(CodexStatusQuota{}, nil) == nil, "沒有數字就不是讀數")
}

func TestStatuslineMaps(t *testing.T) {
	p := jsonValue(t, `{"hook_event_name":"StatusLine","rate_limits":{
		"five_hour":{"used_percentage":3.5,"resets_at":1788650185},
		"seven_day":{"used_percentage":22,"resets_at":1789179340}}}`)
	q := QuotaFromStatusline(p, strp("cc1"))
	if q == nil {
		t.Fatal("expected a statusline reading")
	}
	equal(t, q.FiveHour.UsedPct, 3.5, "5h 用量")
	check(t, q.Fable == nil, "沒有 fable 桶")
	equal(t, *q.Account, "cc1", "帳號")
	equal(t, q.Source, "statusline", "來源")
	check(t, QuotaFromStatusline(jsonValue(t, `{"model": {}}`), nil) == nil, "沒有 rate_limits 就不是讀數")
}

func TestStatuslinePicksUpAFableBucketIfItAppears(t *testing.T) {
	p := jsonValue(t, `{"rate_limits":{
		"five_hour":{"used_percentage":3.5,"resets_at":1788650185},
		"seven_day":{"used_percentage":22,"resets_at":1789179340},
		"fable":{"used_percentage":61,"resets_at":1789179340}}}`)
	q := QuotaFromStatusline(p, nil)
	if q == nil {
		t.Fatal("expected a statusline reading")
	}
	equal(t, q.SevenDay.UsedPct, 22.0, "7d")
	equal(t, q.Fable.UsedPct, 61.0, "fable")
}
