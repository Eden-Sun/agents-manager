package quota

import (
	"encoding/json"
	"math"
	"sort"
	"strconv"
)

type CodexStatusQuota struct {
	FiveHourLeft *float64
	WeeklyLeft   *float64
}

func obj(v any) (map[string]any, bool) {
	m, ok := v.(map[string]any)
	return m, ok
}

func field(v any, key string) any {
	m, ok := obj(v)
	if !ok {
		return nil
	}
	return m[key]
}

func asF64(v any) (float64, bool) {
	switch x := v.(type) {
	case float64:
		return x, true
	case json.Number:
		f, err := strconv.ParseFloat(string(x), 64)
		return f, err == nil
	}
	return 0, false
}

func asI64(v any) (int64, bool) {
	switch x := v.(type) {
	case float64:
		if x != math.Trunc(x) || math.IsInf(x, 0) {
			return 0, false
		}
		return f64ToI64(x), true
	case json.Number:
		n, err := strconv.ParseInt(string(x), 10, 64)
		return n, err == nil
	}
	return 0, false
}

func f64ToI64(f float64) int64 {
	switch {
	case math.IsNaN(f):
		return 0
	case f >= math.MaxInt64:
		return math.MaxInt64
	case f <= math.MinInt64:
		return math.MinInt64
	}
	return int64(f)
}

func asStr(v any) (string, bool) {
	s, ok := v.(string)
	return s, ok
}

func strOpt(v any) *string {
	if s, ok := asStr(v); ok {
		return &s
	}
	return nil
}

func QuotaFromCodex(result any) *Quota {
	rl := field(result, "rateLimits")
	if rl == nil {
		return nil
	}
	window := func(v any) *Window {
		if v == nil {
			return nil
		}
		used, ok := asF64(field(v, "usedPercent"))
		if !ok {
			return nil
		}
		return &Window{UsedPct: used, ResetsAt: unixOpt(field(v, "resetsAt"))}
	}
	mins := func(v any) (int64, bool) {
		if v == nil {
			return 0, false
		}
		return asI64(field(v, "windowDurationMins"))
	}
	p, s := field(rl, "primary"), field(rl, "secondary")
	var five, seven *Window
	for _, w := range []any{p, s} {
		if m, ok := mins(w); ok {
			switch m {
			case 300:
				five = window(w)
			case 10080:
				seven = window(w)
			}
		}
	}
	if five == nil && seven == nil {
		five = window(p)
		seven = window(s)
	}
	if five == nil && seven == nil {
		return nil
	}
	return &Quota{
		FiveHour:     five,
		SevenDay:     seven,
		ResetCredits: codexResetCredits(result),
		Plan:         strOpt(field(rl, "planType")),
		UpdatedAt:    NowString(),
		Source:       "codex-app-server",
		Host:         LocalHost,
	}
}

func unixOpt(v any) *string {
	if s, ok := UnixToRFC3339(v); ok {
		return &s
	}
	return nil
}

func codexResetCredits(result any) *ResetCredits {
	rc := field(result, "rateLimitResetCredits")
	if rc == nil {
		return nil
	}
	available, _ := asI64(field(rc, "availableCount"))
	credits := []ResetCredit{}
	if arr, ok := field(rc, "credits").([]any); ok {
		for _, c := range arr {
			status, ok := asStr(field(c, "status"))
			if !ok || (status != "available" && status != "redeeming") {
				continue
			}
			id, _ := asStr(field(c, "id"))
			credits = append(credits, ResetCredit{
				ID:        id,
				Title:     strOpt(field(c, "title")),
				Status:    status,
				GrantedAt: unixOpt(field(c, "grantedAt")),
				ExpiresAt: unixOpt(field(c, "expiresAt")),
			})
		}
	}
	sort.SliceStable(credits, func(i, j int) bool {
		return expiryKey(credits[i].ExpiresAt) < expiryKey(credits[j].ExpiresAt)
	})
	rcOut := &ResetCredits{Available: available, Credits: credits}
	if len(credits) > 0 {
		rcOut.Title = credits[0].Title
		rcOut.ExpiresAt = credits[0].ExpiresAt
	}
	return rcOut
}

func expiryKey(at *string) int64 {
	if at == nil {
		return math.MaxInt64
	}
	t, ok := ParseUTC(*at)
	if !ok {
		return math.MaxInt64
	}
	return t.Unix()
}

func QuotaFromStatusline(payload any, account *string) *Quota {
	rl := field(payload, "rate_limits")
	if rl == nil {
		return nil
	}
	window := func(v any) *Window {
		if v == nil {
			return nil
		}
		used, ok := asF64(field(v, "used_percentage"))
		if !ok {
			return nil
		}
		return &Window{UsedPct: used, ResetsAt: unixOpt(field(v, "resets_at"))}
	}
	five := window(field(rl, "five_hour"))
	seven := window(field(rl, "seven_day"))
	fable := window(field(rl, "fable"))
	if fable == nil {
		fable = window(field(rl, "seven_day_fable"))
	}
	if five == nil && seven == nil {
		return nil
	}
	fromText := false
	if fable == nil {
		if text, ok := asStr(field(payload, "status_line")); ok {
			if used, ok := FableUsedFromStatusText(text); ok {
				fable, fromText = &Window{UsedPct: used}, true
			}
		}
	}
	pending, _ := field(payload, "status_line_pending").(bool)
	return &Quota{
		FiveHour:     five,
		SevenDay:     seven,
		Fable:        fable,
		fableText:    fromText,
		fablePending: pending && fable == nil,
		UpdatedAt:    NowString(),
		Source:       "statusline",
		Account:      account,
		Host:         LocalHost,
	}
}

func QuotaFromCodexStatus(q CodexStatusQuota, account *string) *Quota {
	win := func(left *float64) *Window {
		if left == nil {
			return nil
		}
		used := 100 - *left
		used = math.Max(0, math.Min(100, used))
		return &Window{UsedPct: used}
	}
	five, seven := win(q.FiveHourLeft), win(q.WeeklyLeft)
	if five == nil && seven == nil {
		return nil
	}
	return &Quota{
		FiveHour:  five,
		SevenDay:  seven,
		UpdatedAt: NowString(),
		Source:    "codex-statusline",
		Account:   account,
		Host:      LocalHost,
	}
}

func CodexReadingAfterHit(hit *LimitHit, fresh *Quota) bool {
	if fresh.Source != "codex-app-server" {
		return false
	}
	reading, ok1 := ParseUTC(fresh.UpdatedAt)
	at, ok2 := ParseUTC(hit.At)
	return ok1 && ok2 && !reading.Before(at)
}
