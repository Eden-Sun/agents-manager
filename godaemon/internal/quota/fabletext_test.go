package quota

import (
	"fmt"
	"testing"
	"time"
)

func TestFableUsedFromStatusText(t *testing.T) {
	cases := []struct {
		text string
		used float64
		ok   bool
	}{
		{"edans | repo | OP5 ctx 12% | 5h:- | 7d left 100%(rst 1d 3h) | F5 left 100%", 0, true},
		{"a | 7d left 60% | F5 left 37%", 63, true},
		{"a | 7d:60%(rst 1d) | F5:8%", 92, true},
		{"a | 7d:60% | F5: 8%", 92, true},
		{"F5 left 0%", 100, true},
		{"a | 7d left 60%", 0, false},
		{"", 0, false},
		{"a | F5 left 101%", 0, false},
		{"a | F5 left -3%", 0, false},
		{"a | F5 left %", 0, false},
		{"a | XF5 left 40%", 0, false},
		{"a | F5 used 40%", 0, false},
		{"a | 5h left 40%", 0, false},
	}
	for _, c := range cases {
		used, ok := FableUsedFromStatusText(c.text)
		if ok != c.ok || used != c.used {
			t.Errorf("%q: got %v %v, want %v %v", c.text, used, ok, c.used, c.ok)
		}
	}
}

func TestStatuslineTakesFableFromTheRelayedTextOnlyWithoutABucket(t *testing.T) {
	text := QuotaFromStatusline(jsonValue(t, `{"status_line":"a | 7d left 78% | F5 left 40%","rate_limits":{"seven_day":{"used_percentage":22}}}`), nil)
	equal(t, text.Fable.UsedPct, 60.0, "fable from text")
	check(t, text.Fable.ResetsAt == nil && text.fableText, "text carries no reset and is marked")
	bucket := QuotaFromStatusline(jsonValue(t, `{"status_line":"a | F5 left 40%","rate_limits":{"seven_day":{"used_percentage":22},"fable":{"used_percentage":61}}}`), nil)
	equal(t, bucket.Fable.UsedPct, 61.0, "the bucket wins")
	check(t, !bucket.fableText, "a bucket is not a text reading")
	none := QuotaFromStatusline(jsonValue(t, `{"status_line":"a | 7d left 78%","rate_limits":{"seven_day":{"used_percentage":22}}}`), nil)
	check(t, none.Fable == nil, "no text, no fable")
}

func TestAFableReadingFromStatusTextIsAcceptedOrTheStoredOneKept(t *testing.T) {
	future := strp(stampIn(48 * time.Hour))
	cases := []struct {
		name      string
		stored    float64
		resets    *string
		age       time.Duration
		left      int
		want      float64
		wantReset *string
	}{
		{"higher is accepted", 40, future, time.Minute, 50, 50, future},
		{"equal is accepted", 40, future, time.Minute, 60, 40, future},
		{"lower against a fresh stored reading is kept", 40, future, 9 * time.Minute, 70, 40, future},
		{"lower against a stored reading older than the script cache is accepted", 40, future, 11 * time.Minute, 70, 30, future},
		{"lower after the stored window ended is accepted", 40, strp(stampIn(-time.Hour)), time.Minute, 95, 5, nil},
		{"lower without a stored reset still keeps a fresh reading", 40, nil, time.Minute, 70, 40, nil},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			e := newTestEnv(t)
			fable := wnd(c.stored, c.resets)
			fable.ObservedAt = strp(stampIn(-c.age))
			e.s.Set(LocalHost, "claude:cc1", Quota{SevenDay: wnd(20, nil), Fable: fable, UpdatedAt: NowString(), Source: "claude-usage", Account: sp("cc1"), Host: LocalHost})
			payload := fmt.Sprintf(`{"status_line":"a | 7d left 79%% | F5 left %d%%","rate_limits":{"seven_day":{"used_percentage":21}}}`, c.left)
			e.s.Set(LocalHost, "claude:cc1", *QuotaFromStatusline(jsonValue(t, payload), sp("cc1")))
			got := e.get(t, QuotaKey(LocalHost, "claude:cc1"))
			equal(t, got.SevenDay.UsedPct, 21.0, "7d follows the status line")
			equal(t, got.Fable.UsedPct, c.want, "fable")
			equal(t, got.Fable.ResetsAt, c.wantReset, "fable reset")
			check(t, !got.fableText, "the marker is not stored")
		})
	}
}

func TestAStatuslineWithoutFableTextLeavesTheStoredFableAlone(t *testing.T) {
	e := newTestEnv(t)
	e.s.Set(LocalHost, "claude:cc1", Quota{SevenDay: wnd(20, nil), Fable: wnd(66, nil), UpdatedAt: NowString(), Source: "claude-usage", Account: sp("cc1"), Host: LocalHost})
	e.s.Set(LocalHost, "claude:cc1", *QuotaFromStatusline(jsonValue(t, `{"status_line":"a | 7d left 79%","rate_limits":{"seven_day":{"used_percentage":21}}}`), sp("cc1")))
	equal(t, e.get(t, QuotaKey(LocalHost, "claude:cc1")).Fable.UsedPct, 66.0, "fable")
}

func TestAReadingWhoseFableTextIsStillComingDoesNotAgeTheStoredFable(t *testing.T) {
	now := clock()
	real := clock
	t.Cleanup(func() { clock = real })
	at := func(d time.Duration) { clock = func() time.Time { return now.Add(d) } }
	e := newTestEnv(t)
	set := func(d time.Duration, payload string) Quota {
		at(d)
		q := QuotaFromStatusline(jsonValue(t, payload), sp("cc1"))
		q.UpdatedAt = FormatTime(now.Add(d))
		e.s.Set("box", "claude:cc1", *q)
		return e.get(t, QuotaKey("box", "claude:cc1"))
	}
	aged := func(q Quota) bool { return *q.Fable.ObservedAt < q.UpdatedAt }
	text := `{"status_line":"F5 left 40%","rate_limits":{"seven_day":{"used_percentage":21}}}`
	pending := `{"status_line_pending":true,"rate_limits":{"seven_day":{"used_percentage":22}}}`
	none := `{"rate_limits":{"seven_day":{"used_percentage":23}}}`

	check(t, !aged(set(0, text)), "the text brings both")
	held := set(10*time.Minute, pending)
	check(t, !aged(held), "a pending reading is held even after a long idle time")
	equal(t, held.SevenDay.UsedPct, 22.0, "7d is taken at once")
	equal(t, *held.SevenDay.ObservedAt, FormatTime(now.Add(10*time.Minute)), "7d carries its own time")
	check(t, !aged(set(10*time.Minute+30*time.Second, pending)), "a second one within the grace")
	check(t, aged(set(10*time.Minute+50*time.Second, pending)), "the text never came")
	check(t, aged(set(10*time.Minute+51*time.Second, pending)), "a Fable already behind is not hidden")
	check(t, !aged(set(11*time.Minute, text)), "the text clears it")
	check(t, !aged(set(20*time.Minute, pending)), "and a new grace starts")
	check(t, aged(set(20*time.Minute+time.Second, none)), "a finished line without Fable is not held")
}
