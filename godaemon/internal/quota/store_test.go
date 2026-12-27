package quota

import (
	"encoding/json"
	"fmt"
	"math"
	"testing"
	"time"
)

func insertCacheRow(t *testing.T, e *testEnv, key string, q Quota, updated string) {
	t.Helper()
	raw, err := json.Marshal(q)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.db.Exec("INSERT INTO quota_cache (key, quota_json, updated_at) VALUES (?,?,?)", key, string(raw), updated); err != nil {
		t.Fatal(err)
	}
}

func csl(five, seven *Window) Quota {
	q := codexQ("statusline", nil)
	q.FiveHour = five
	q.SevenDay = seven
	return q
}

func claudeSevenDay(t *testing.T, e *testEnv) float64 {
	t.Helper()
	return e.get(t, "claude").SevenDay.UsedPct
}

func TestAFreshCriticalStatuslineIsNotExcusedByAnInheritedPastReset(t *testing.T) {
	e := newTestEnv(t)
	key := QuotaKey(LocalHost, "codex")
	probe := codexQ("codex-app-server", nil)
	probe.UpdatedAt = stampIn(-3 * time.Hour)
	probe.SevenDay = wnd(20, strp(stampIn(-time.Hour)))
	e.s.Set(LocalHost, "codex", probe)

	status := codexQ("codex-statusline", nil)
	status.UpdatedAt = NowString()
	status.SevenDay = wnd(97, nil)
	e.s.Set(LocalHost, "codex", status)

	got := e.get(t, key)
	now := clock()
	equal(t, got.SevenDay.UsedPct, 97.0, "前提：新讀數真的進去了")
	check(t, got.Exhausted(SevenDay, now), "剛讀到的 97% 不能因為繼承了一個過去的重置時間就被放行")
	equal(t, got.SevenDay.ResetsAt, (*string)(nil), "過去的 resets_at 不沿用")
}

func TestAnUnparseableResetTimeIsNotCarriedForwardAndDoesNotExcuseACriticalReading(t *testing.T) {
	e := newTestEnv(t)
	key := QuotaKey(LocalHost, "codex")

	first := codexQ("codex-app-server", nil)
	first.UpdatedAt = NowString()
	first.SevenDay = wnd(20, strp("not-a-timestamp"))
	e.s.Set(LocalHost, "codex", first)

	status := codexQ("codex-statusline", nil)
	status.UpdatedAt = NowString()
	status.SevenDay = wnd(97, nil)
	e.s.Set(LocalHost, "codex", status)

	got := e.get(t, key)
	w := got.SevenDay
	equal(t, w.UsedPct, 97.0, "前提：新讀數進去了")
	equal(t, w.ResetsAt, (*string)(nil), "解不開的重置時間不該被沿用下去")
	check(t, got.Exhausted(SevenDay, clock()), "97% 用掉不能因為一個解不開的時間戳就被放行")
}

func TestAReadingWhoseEveryTimestampIsBrokenDoesNotBlockForever(t *testing.T) {
	e := newTestEnv(t)
	key := QuotaKey(LocalHost, "claude")
	q := codexQ("boot", nil)
	q.UpdatedAt = NowString()
	q.FiveHour = &Window{UsedPct: 100, ResetsAt: strp("garbage"), ObservedAt: strp("also-garbage")}
	insertCacheRow(t, e, key, q, "not-a-timestamp")

	e.loadCache(t, e.s)
	got := e.get(t, key)
	five := got.FiveHour
	if five == nil {
		t.Fatal("窗留著")
	}
	equal(t, five.ResetsAt, (*string)(nil), "壞的重置時間丟掉")
	equal(t, five.ObservedAt, (*string)(nil), "壞的觀測時間也丟掉")
	now := clock()
	check(t, !got.Exhausted(FiveHour, now), "全壞的讀數不可以永久算用盡")
	check(t, got.UsableWindow(FiveHour, now) == nil, "當成沒有讀數")
}

func TestBootDropsAnUnparseableResetTimeFromTheCache(t *testing.T) {
	e := newTestEnv(t)
	key := QuotaKey(LocalHost, "claude")
	q := codexQ("boot", nil)
	q.UpdatedAt = NowString()
	q.FiveHour = &Window{UsedPct: 100, ResetsAt: strp("not-a-timestamp"), ObservedAt: strp(NowString())}
	good := stampIn(3 * 24 * time.Hour)
	q.SevenDay = &Window{UsedPct: 10, ResetsAt: strp(good), ObservedAt: strp(NowString())}
	insertCacheRow(t, e, key, q, NowString())

	e.loadCache(t, e.s)
	got := e.get(t, key)
	five := got.FiveHour
	if five == nil {
		t.Fatal("窗本身留著，只是沒有重置時間")
	}
	equal(t, five.ResetsAt, (*string)(nil), "解不開的重置時間載回來時要丟掉")
	check(t, !five.ResetPassed(clock()), "沒有重置時間＝不知道，不是「已重置」")
	check(t, got.Exhausted(FiveHour, clock()), "見底的讀數不能因為一個壞時間戳就被放行")
	equal(t, *got.SevenDay.ResetsAt, good, "解得開的不動")
}

func TestAFreshlyObservedCriticalWindowWithItsOwnPastResetStillBlocks(t *testing.T) {
	e := newTestEnv(t)
	key := QuotaKey(LocalHost, "codex")
	probe := codexQ("codex-app-server", nil)
	probe.UpdatedAt = NowString()
	probe.SevenDay = wnd(97, strp(stampIn(-time.Minute)))
	e.s.Set(LocalHost, "codex", probe)

	got := e.get(t, key)
	w := got.SevenDay
	check(t, w.ResetsAt != nil, "前提：這個過期時刻是讀數自己帶的，不是沿用來的")
	check(t, !w.ResetPassed(clock()), "觀測時間比重置新 → 不算跨過重置")
	check(t, got.Exhausted(SevenDay, clock()), "剛讀到的 97% 要算用盡")
}

func TestACarriedOverWindowKeepsItsOwnAgeAcrossRepeatedStatuslines(t *testing.T) {
	e := newTestEnv(t)
	key := QuotaKey(LocalHost, "claude")
	first := codexQ("statusline", nil)
	first.UpdatedAt = stampIn(-6 * time.Hour)
	first.FiveHour = wnd(100, nil)
	first.SevenDay = wnd(10, nil)
	e.s.Set(LocalHost, "claude", first)

	for i := 0; i < 3; i++ {
		later := codexQ("statusline", nil)
		later.UpdatedAt = NowString()
		later.FiveHour = nil
		later.SevenDay = wnd(10, nil)
		e.s.Set(LocalHost, "claude", later)
	}

	got := e.get(t, key)
	equal(t, got.FiveHour.UsedPct, 100.0, "前提：5h 真的被沿用了")
	check(t, got.UpdatedAt > stampIn(-time.Minute), "前提：整筆的 updated_at 是現在")
	observed := got.FiveHour.ObservedAt
	if observed == nil {
		t.Fatal("沿用的窗要帶著自己的觀測時間")
	}
	check(t, *observed < stampIn(-5*time.Hour), fmt.Sprintf("觀測時間要留在 6 小時前：%s", *observed))

	now := clock()
	check(t, !got.Exhausted(FiveHour, now), "5h 的讀數 6 小時前觀測、又沒有 resets_at → 不算用盡")
	check(t, got.UsableWindow(FiveHour, now) == nil, "當成沒有讀數")
	check(t, got.UsableWindow(SevenDay, now) != nil, "7d 仍可用")
}

func TestRecordingALimitHitDoesNotResetAWindowsAge(t *testing.T) {
	e := newTestEnv(t)
	first := codexQ("statusline", nil)
	first.UpdatedAt = stampIn(-6 * time.Hour)
	first.FiveHour = wnd(100, nil)
	first.SevenDay = wnd(10, nil)
	e.s.Set(LocalHost, "claude", first)

	until := stampIn(time.Hour)
	check(t, e.s.SeedLimitHit(LocalHost, "claude", until, "You've hit your limit", sp("five_hour")), "撞限種進去")
	got := e.get(t, QuotaKey(LocalHost, "claude"))
	observed := got.FiveHour.ObservedAt
	if observed == nil {
		t.Fatal("窗還在，觀測時間也還在")
	}
	check(t, *observed < stampIn(-5*time.Hour), fmt.Sprintf("撞限記錄不該把年齡重設：%s", *observed))
}

func TestAnOldStatuslineSnapshotCannotReplaceNewerQuotaWindows(t *testing.T) {
	e := newTestEnv(t)
	now := clock()
	current := codexQ("statusline", nil)
	current.FiveHour = winAt(0, now.Add(4*time.Hour))
	current.SevenDay = winAt(0, now.Add(6*24*time.Hour))
	current.Fable = winAt(0, now.Add(6*24*time.Hour))
	e.s.Set(LocalHost, "claude", current)

	stale := codexQ("statusline", nil)
	stale.FiveHour = winAt(99, now.Add(3*time.Hour))
	stale.SevenDay = winAt(99, now.Add(5*24*time.Hour))
	stale.Fable = winAt(99, now.Add(5*24*time.Hour))
	e.s.Set(LocalHost, "claude", stale)

	q := e.get(t, "claude")
	equal(t, q.FiveHour.UsedPct, 0.0, "5h")
	equal(t, q.SevenDay.UsedPct, 0.0, "7d")
	equal(t, q.Fable.UsedPct, 0.0, "fable")
}

func TestASameWindowStatuslineCannotDecreaseUsageButUsageProbeCanCorrectIt(t *testing.T) {
	e := newTestEnv(t)
	reset := clock().Add(4 * time.Hour)
	current := codexQ("statusline", nil)
	current.FiveHour = winAt(40, reset)
	e.s.Set(LocalHost, "claude", current)

	stale := codexQ("statusline", nil)
	stale.FiveHour = winAt(10, reset)
	e.s.Set(LocalHost, "claude", stale)
	equal(t, e.get(t, "claude").FiveHour.UsedPct, 40.0, "同窗的 statusLine 不能把用量往下拉")

	probe := codexQ("claude-usage", nil)
	probe.FiveHour = winAt(12, reset)
	e.s.Set(LocalHost, "claude", probe)
	q := e.get(t, "claude")
	equal(t, q.Source, "claude-usage", "來源")
	equal(t, q.FiveHour.UsedPct, 12.0, "探測直接覆寫")
}

func TestOneIdleSessionCannotLockTheSevenDayWindowHigh(t *testing.T) {
	now := clock()
	fiveReset := now.Add(3 * time.Hour)
	sevenReset := now.Add(48 * time.Hour)
	fresh := func() Quota { return csl(winAt(6, fiveReset), winAt(12, sevenReset)) }
	idles := []Quota{
		csl(nil, winAt(97, sevenReset)),
		csl(winAt(2, fiveReset), winAt(97, sevenReset)),
	}
	for _, idle := range idles {
		for _, position := range []int{0, 9, 17} {
			e := newTestEnv(t)
			for i := 0; i < 18; i++ {
				q := fresh()
				if i == position {
					q = idle.Clone()
				}
				e.s.Set(LocalHost, "claude", q)
			}
			equal(t, claudeSevenDay(t, e), 12.0, fmt.Sprintf("閒置 session 排在第 %d 個", position))
		}
	}
}

func TestAFresherFiveHourReadingReleasesAHighSevenDayValue(t *testing.T) {
	e := newTestEnv(t)
	now := clock()
	sevenReset := now.Add(48 * time.Hour)
	fiveReset := now.Add(3 * time.Hour)
	e.s.Set(LocalHost, "claude", csl(nil, winAt(97, sevenReset)))
	equal(t, claudeSevenDay(t, e), 97.0, "前提")
	e.s.Set(LocalHost, "claude", csl(winAt(1, fiveReset), winAt(12, sevenReset)))
	equal(t, claudeSevenDay(t, e), 12.0, "開了新 5h 窗的讀數比較新")
	e.s.Set(LocalHost, "claude", csl(winAt(1, fiveReset), winAt(13, sevenReset)))
	e.s.Set(LocalHost, "claude", csl(winAt(1, fiveReset), winAt(12, sevenReset)))
	equal(t, claudeSevenDay(t, e), 13.0, "5h 一樣新時分不出先後，同窗照舊取大")
	e.s.Set(LocalHost, "claude", csl(winAt(3, fiveReset), winAt(12.5, sevenReset)))
	equal(t, claudeSevenDay(t, e), 12.5, "5h 用量比較高＝比較新的回合，可以往下修")
}

func TestAUsageProbeAndTheStatuslineAgreeOnTheWindowDespiteMillisecondJitter(t *testing.T) {
	e := newTestEnv(t)
	now := clock()
	fiveReset := now.Add(3 * time.Hour)
	sevenReset := now.Add(48 * time.Hour)
	jitter := 594 * time.Millisecond
	e.s.Set(LocalHost, "claude", csl(nil, winAt(97, sevenReset)))
	probe := codexQ("claude-usage", nil)
	probe.FiveHour = winAt(6, fiveReset.Add(jitter))
	probe.SevenDay = winAt(12, sevenReset.Add(jitter))
	e.s.Set(LocalHost, "claude", probe)
	equal(t, claudeSevenDay(t, e), 12.0, "探測直接覆寫")

	e.s.Set(LocalHost, "claude", csl(nil, winAt(97, sevenReset)))
	e.s.Set(LocalHost, "claude", csl(winAt(5, fiveReset), winAt(97, sevenReset)))
	equal(t, claudeSevenDay(t, e), 12.0, "比探測舊的 statusLine 不能把 97 蓋回來")

	e.s.Set(LocalHost, "claude", csl(winAt(7, fiveReset), winAt(13, sevenReset)))
	q := e.get(t, "claude")
	equal(t, q.Source, "statusline", "同窗、5h 比探測多：比較新的讀數要收")
	equal(t, q.SevenDay.UsedPct, 13.0, "7d")
}

func TestTheStatusLineUpdatesTheNumbersWithoutLosingTheResetTime(t *testing.T) {
	e := newTestEnv(t)
	fiveReset := stampIn(4 * time.Hour)
	sevenReset := stampIn(6 * 24 * time.Hour)
	fromServer := Quota{
		FiveHour:     wnd(0, strp(fiveReset)),
		SevenDay:     wnd(50, strp(sevenReset)),
		ResetCredits: &ResetCredits{Available: 1},
		Plan:         strp("plus"),
		UpdatedAt:    NowString(),
		Source:       "codex-app-server",
		Host:         LocalHost,
	}
	e.s.Set(LocalHost, "codex", fromServer)

	seen := QuotaFromCodexStatus(CodexStatusQuota{FiveHourLeft: ptrF(90), WeeklyLeft: ptrF(48)}, nil)
	if seen == nil {
		t.Fatal("expected a status-line reading")
	}
	e.s.Set(LocalHost, "codex", *seen)

	q := e.get(t, "codex")
	equal(t, q.Source, "codex-statusline", "來源")
	equal(t, q.FiveHour.UsedPct, 10.0, "90% left = 10% used")
	equal(t, q.SevenDay.UsedPct, 52.0, "7d")
	equal(t, *q.FiveHour.ResetsAt, fiveReset, "重置時間沿用")
	equal(t, *q.SevenDay.ResetsAt, sevenReset, "重置時間沿用")
	check(t, q.ResetCredits != nil, "重置券只有 app-server 讀得到，不能被洗掉")
}

func TestAPartialReadingKeepsTheWindowItCouldNotSee(t *testing.T) {
	e := newTestEnv(t)
	full := codexQ("codex-app-server", nil)
	full.FiveHour = wnd(30, strp("2026-09-13T19:22:00.000Z"))
	full.SevenDay = wnd(76, strp("2026-09-18T00:00:00.000Z"))
	e.s.Set(LocalHost, "codex", full)

	partial := codexQ("codex-statusline", nil)
	partial.FiveHour = wnd(64, nil)
	partial.SevenDay = nil
	e.s.Set(LocalHost, "codex", partial)

	q := e.get(t, "codex")
	equal(t, q.FiveHour.UsedPct, 64.0, "看得到的那條要更新")
	equal(t, q.SevenDay.UsedPct, 76.0, "看不到的那條沿用，不是清空")
	equal(t, *q.SevenDay.ResetsAt, "2026-09-18T00:00:00.000Z", "沿用的重置時間")
}

func TestASplitKeyLeftFromBeforeIdentitiesWereKnownIsDroppedOnceTheyAre(t *testing.T) {
	e := newTestEnv(t)
	reading := func(pct float64) Quota {
		q := codexQ("statusline", nil)
		q.FiveHour = wnd(pct, nil)
		return q
	}
	equal(t, QuotaBaseForHost(e.ids, LocalHost, "claude", sp("cc0")), "claude:cc0", "偵測之前分開")
	e.s.Set(LocalHost, "claude:cc0", reading(1))
	e.s.Set(LocalHost, "claude:cc1", reading(40))
	e.s.Set(LocalHost, "claude:nobody", reading(50))
	e.s.Set("mac_builder", "claude:cc0", reading(60))

	e.ids.detect(LocalHost,
		IdentityCfg{Name: "cc0", Kind: "claude", Env: envOf()},
		IdentityCfg{Name: "cc1", Kind: "claude", Env: envOf("CLAUDE_CONFIG_DIR", "$HOME/.claude-cc1")},
	)
	equal(t, QuotaBaseForHost(e.ids, LocalHost, "claude", sp("cc0")), "claude", "偵測完：cc0 共用預設帳號")
	e.s.Set(LocalHost, "claude", reading(25))

	if _, ok := e.s.Get("claude:cc0"); ok {
		t.Error("殘留的分開那格清掉")
	}
	claude := e.get(t, "claude")
	equal(t, claude.FiveHour.UsedPct, 25.0, "裸 key 的讀數")
	if _, ok := e.s.Get("claude:cc1"); !ok {
		t.Error("有自己帳號目錄的照舊分開")
	}
	if _, ok := e.s.Get("claude:nobody"); !ok {
		t.Error("查不到的身份寧可保留")
	}
	if _, ok := e.s.Get(QuotaKey("mac_builder", "claude:cc0")); !ok {
		t.Error("別台主機的不受影響")
	}
}

func TestTheStatusLineWritesWhereTheLookupReadsAndKeepsTheLimitHit(t *testing.T) {
	e := newTestEnv(t)
	base := QuotaBase("codex", sp("astra"))
	equal(t, base, "codex:astra", "身份分開")
	equal(t, QuotaBase("codex", nil), "codex", "沒指定身份")
	equal(t, QuotaBaseDefaultAware("codex", sp("cc0"), true), "codex", "共用預設帳號")
	equal(t, QuotaBaseDefaultAware("codex", sp("cc2"), false), "codex:cc2", "自己的帳號")
	equal(t, QuotaBaseDefaultAware("codex", nil, true), "codex", "沒指定身份")
	equal(t, QuotaBaseDefaultAware("claude", sp("cc1"), false), "claude:cc1", "claude 分開")
	equal(t, QuotaBase("codex", sp("  ")), "codex", "空白身份就是沒指定")

	hit := LimitHit{Message: "You've hit your usage limit.", Until: strp("2999-01-01T00:00:00Z"), At: NowString()}
	server := QuotaFromCodexStatus(CodexStatusQuota{FiveHourLeft: ptrF(50), WeeklyLeft: ptrF(50)}, sp("astra"))
	if server == nil {
		t.Fatal("expected a reading")
	}
	server.LimitHit = &hit
	server.Source = "codex-app-server"
	e.s.Set(LocalHost, base, *server)

	fresh := QuotaFromCodexStatus(CodexStatusQuota{FiveHourLeft: ptrF(90), WeeklyLeft: ptrF(48)}, sp("astra"))
	if fresh == nil {
		t.Fatal("expected a reading")
	}
	check(t, fresh.LimitHit == nil, "狀態列本來就讀不到這一格")
	e.s.Set(LocalHost, base, *fresh)

	q := e.get(t, QuotaKey(LocalHost, base))
	equal(t, q.Source, "codex-statusline", "來源分得出來")
	equal(t, q.FiveHour.UsedPct, 10.0, "5h")
	check(t, q.LimitHit != nil, "撞上限那一格要留著")
}

func TestAStatuslineReadingKeepsTheProbesFableWindow(t *testing.T) {
	e := newTestEnv(t)
	probe := Quota{
		FiveHour:  wnd(10, nil),
		SevenDay:  wnd(20, nil),
		Fable:     wnd(66, nil),
		UpdatedAt: NowString(),
		Source:    "claude-usage",
		Account:   sp("cc1"),
		Host:      LocalHost,
	}
	e.s.Set(LocalHost, "claude:cc1", probe)
	status := Quota{
		FiveHour:  wnd(11, nil),
		SevenDay:  wnd(21, nil),
		UpdatedAt: NowString(),
		Source:    "statusline",
		Account:   sp("cc1"),
		Host:      LocalHost,
	}
	e.s.Set(LocalHost, "claude:cc1", status)
	got := e.get(t, QuotaKey(LocalHost, "claude:cc1"))
	equal(t, got.FiveHour.UsedPct, 11.0, "the fresher 5h wins")
	equal(t, got.Fable.UsedPct, 66.0, "the Fable window the statusLine cannot see survives")
}

func TestAClaudeUsageReportWithoutFableDropsOnlyAnExpiredFableWindow(t *testing.T) {
	aged := func(age time.Duration) *Window {
		w := wnd(43, nil)
		w.ObservedAt = strp(stampIn(-age))
		return w
	}
	cases := []struct {
		name   string
		old    *Window
		source string
		seven  *Window
		kept   bool
	}{
		{"reset passed", wnd(43, strp(stampIn(-time.Hour))), "claude-usage", wnd(21, nil), false},
		{"no reset, a week old", aged(SevenDayLen), "claude-usage", wnd(21, nil), false},
		{"reset ahead", wnd(43, strp(stampIn(time.Hour))), "claude-usage", wnd(21, nil), true},
		{"no reset, recent", aged(time.Hour), "claude-usage", wnd(21, nil), true},
		{"statusline", wnd(43, strp(stampIn(-time.Hour))), "statusline", wnd(21, nil), true},
		{"partial report", wnd(43, strp(stampIn(-time.Hour))), "claude-usage", nil, true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			e := newTestEnv(t)
			key := QuotaKey(LocalHost, "claude:cc1")
			e.s.Set(LocalHost, "claude:cc1", Quota{SevenDay: wnd(20, nil), Fable: c.old, UpdatedAt: NowString(), Source: "claude-usage"})
			var emitted Quota
			e.s.emit = func(_ string, payload map[string]any) {
				raw, err := json.Marshal(payload)
				if err != nil {
					t.Fatal(err)
				}
				var event struct {
					Quota Quota `json:"quota"`
				}
				if err := json.Unmarshal(raw, &event); err != nil {
					t.Fatal(err)
				}
				emitted = event.Quota
			}
			e.s.Set(LocalHost, "claude:cc1", Quota{FiveHour: wnd(11, nil), SevenDay: c.seven, UpdatedAt: NowString(), Source: c.source})
			restarted := e.restart()
			e.loadCache(t, restarted)
			equal(t, e.get(t, key).Fable != nil, c.kept, "memory")
			equal(t, e.get2(t, restarted, key).Fable != nil, c.kept, "cache row")
			equal(t, emitted.Fable != nil, c.kept, "event")
		})
	}
}

func TestAgyUsageWithoutArgonClearsStaleArgonWeeklyWhileLimitHitKeepsIt(t *testing.T) {
	e := newTestEnv(t)
	argon := Window{
		ObservedAt: strp("2026-11-23T20:13:34.000Z"),
		UsedPct:    98.7,
		ResetsAt:   strp("2026-11-29T16:19:09.000Z"),
	}
	initial := Quota{
		FiveHour:    wnd(10, nil),
		SevenDay:    wnd(20, nil),
		ArgonWeekly: &argon,
		UpdatedAt:   "2026-11-23T20:13:34.000Z",
		Source:      "agy-usage",
		Host:        LocalHost,
	}
	e.s.Set(LocalHost, "agy:ag2", initial)
	key := QuotaKey(LocalHost, "agy:ag2")
	check(t, e.get(t, key).ArgonWeekly != nil, "前提：argon 進來了")

	partial := Quota{
		FiveHour:  wnd(100, nil),
		UpdatedAt: "2026-11-24T10:00:00.000Z",
		Source:    "agy-limit-hit",
		Host:      LocalHost,
	}
	e.s.Set(LocalHost, "agy:ag2", partial)
	equal(t, e.get(t, key).ArgonWeekly, &argon, "撞限讀數不清 argon")

	fresh := Quota{
		FiveHour:  wnd(23, nil),
		SevenDay:  wnd(45, nil),
		UpdatedAt: "2026-11-25T03:09:43.000Z",
		Source:    "agy-usage",
		Host:      LocalHost,
	}
	e.s.Set(LocalHost, "agy:ag2", fresh)
	check(t, e.get(t, key).ArgonWeekly == nil, "agy-usage 不帶 argon：清掉舊的")
}

func TestACodexLimitHitOutlivesAnOlderAppServerPoll(t *testing.T) {
	e := newTestEnv(t)
	key := QuotaKey(LocalHost, "codex")
	hit := LimitHit{Message: "ERROR: You've hit your usage limit.", At: "2026-09-13T14:15:30.000Z"}
	blocked := codexQ("codex-limit-hit", &hit)
	blocked.UpdatedAt = "2026-09-13T14:15:30.000Z"
	e.s.Set(LocalHost, "codex", blocked)
	poll := codexQ("codex-app-server", nil)
	poll.UpdatedAt = "2026-09-13T14:14:00.000Z"
	e.s.Set(LocalHost, "codex", poll)
	check(t, e.get(t, key).LimitHit != nil, "量表滿了不代表 CLI 收得下一句話")
	e.s.ClearLimitHit(LocalHost, "codex")
	check(t, e.get(t, key).LimitHit == nil, "成功回合清掉撞限")
}

func TestAClaudeHitIsCorrectedByLaterReadingsOfItsOwnBucket(t *testing.T) {
	e := newTestEnv(t)
	now := clock()
	at := now.Add(-time.Hour)
	hit := LimitHit{
		Message: "You've reached your Fable limit",
		Until:   strp(stampAt(at.Add(7 * 24 * time.Hour))),
		At:      stampAt(at),
		Bucket:  sp("fable"),
	}
	banner := codexQ("claude-limit-hit", &hit)
	banner.FiveHour = nil
	banner.SevenDay = nil
	e.s.Set(LocalHost, "claude:cc1", banner)

	tomorrow := stampAt(now.Add(20 * time.Hour))
	usage := codexQ("claude-usage", nil)
	usage.Fable = wnd(100, strp(tomorrow))
	e.s.Set(LocalHost, "claude:cc1", usage)
	equal(t, hitUntil(e.s, "claude:cc1"), strp(tomorrow), "保底的 7 天要被那一桶自己的重置時間截短")

	status := codexQ("statusline", nil)
	status.FiveHour = wnd(3, strp(stampAt(now.Add(4*time.Hour))))
	e.s.Set(LocalHost, "claude:cc1", status)
	equal(t, hitUntil(e.s, "claude:cc1"), strp(tomorrow), "5h 讀數不改 fable 的截短")

	after := codexQ("claude-usage", nil)
	after.Fable = wnd(0, strp(stampAt(at.Add(7*24*time.Hour+time.Minute))))
	e.s.Set(LocalHost, "claude:cc1", after)
	equal(t, hitUntil(e.s, "claude:cc1"), (*string)(nil), "那一桶重置過了，撞限不能再擋")
}

func TestAReadingOfAWindowThatEndedBeforeTheHitLeavesItAlone(t *testing.T) {
	e := newTestEnv(t)
	now := clock()
	at := now.Add(-10 * time.Minute)
	hit := LimitHit{
		Message: "You've hit your session limit",
		Until:   strp(stampAt(at.Add(5 * time.Hour))),
		At:      stampAt(at),
		Bucket:  sp("five_hour"),
	}
	idle := codexQ("claude-usage", nil)
	idle.FiveHour = wnd(0, strp(stampAt(now.Add(-time.Hour))))
	equal(t, RecalibrateLimitHit(hit, &idle), &hit, "上一個窗的讀數不動它")

	banner := codexQ("claude-limit-hit", &hit)
	banner.FiveHour = nil
	banner.SevenDay = nil
	e.s.Set(LocalHost, "claude:cc1", banner)
	e.s.Set(LocalHost, "claude:cc1", idle)
	equal(t, e.get(t, "claude:cc1").LimitHit, &hit, "經過 set 也還擋著")
}

func TestALimitHitPastItsResetTimeIsDropped(t *testing.T) {
	e := newTestEnv(t)
	past := FormatTime(clock().Add(-time.Minute))
	hit := LimitHit{Message: "ERROR: You've hit your usage limit.", Until: strp(past), At: NowString()}
	e.s.Set(LocalHost, "codex", codexQ("codex-limit-hit", &hit))
	check(t, e.get(t, QuotaKey(LocalHost, "codex")).LimitHit == nil, "過了恢復時間的橫幅不該再擋著畫面")
}

func TestCodexResetCreditsDoNotSurviveAPlanChange(t *testing.T) {
	e := newTestEnv(t)
	cases := []struct {
		key, source, plan string
		kept              bool
	}{
		{"codex:same-plan", "codex-app-server", "plus", true},
		{"codex:plan-changed", "codex-app-server", "prolite", false},
		{"codex:partial-source", "codex-statusline", "prolite", true},
	}
	for _, c := range cases {
		old := codexQ("codex-app-server", nil)
		old.Plan = strp("plus")
		old.ResetCredits = &ResetCredits{Available: 1, Title: strp("Full reset")}
		e.s.Set(LocalHost, c.key, old)
		fresh := codexQ(c.source, nil)
		fresh.Plan = strp(c.plan)
		fresh.ResetCredits = nil
		e.s.Set(LocalHost, c.key, fresh)
		got := e.get(t, QuotaKey(LocalHost, c.key))
		equal(t, got.ResetCredits != nil, c.kept, fmt.Sprintf("%s: %s / %s", c.key, c.source, c.plan))
	}
}

func TestAQuotaReadingFromASupersededHostProbeIsNotPublished(t *testing.T) {
	e := newTestEnv(t)
	reading := func() Quota {
		q := plainQuota(wnd(10, nil), nil, nil)
		q.Host = "build1"
		return q
	}
	fence := e.hosts.fence("build1")
	e.hosts.reconnect("build1")
	if err := e.s.SetFenced("build1", "codex", reading(), fence); err == nil {
		t.Fatal("被換掉的主機探測不該寫入")
	}
	if _, ok := e.s.Get("build1/codex"); ok {
		t.Fatal("舊機器的額度不該出現")
	}
	fresh := e.hosts.fence("build1")
	if err := e.s.SetFenced("build1", "codex", reading(), fresh); err != nil {
		t.Fatal(err)
	}
	if _, ok := e.s.Get("build1/codex"); !ok {
		t.Fatal("新機器的額度要寫進去")
	}
}

func TestAPercentageOutsideZeroToOneHundredNeverReachesTheCacheAsIs(t *testing.T) {
	e := newTestEnv(t)
	w := func(used float64) *Window { return wnd(used, nil) }
	e.s.Set(LocalHost, "claude", plainQuota(w(30), w(40), w(50)))
	e.s.Set(LocalHost, "claude", plainQuota(w(140), w(-20), w(math.NaN())))
	got := e.get(t, "claude")
	equal(t, got.FiveHour.UsedPct, 100.0, "超過 100 夾到 100")
	equal(t, got.SevenDay.UsedPct, 0.0, "負數夾到 0")
	equal(t, got.Fable.UsedPct, 50.0, "NaN 不是讀數：丟掉，沿用上一份的 Fable，不是判成見底")
	for _, bad := range []float64{math.Inf(1), math.Inf(-1), math.NaN()} {
		e.s.Set(LocalHost, "codex", plainQuota(w(bad), w(25), nil))
		c := e.get(t, "codex")
		check(t, c.FiveHour == nil, fmt.Sprintf("%v 的 5h 整格丟掉", bad))
		equal(t, c.SevenDay.UsedPct, 25.0, "7d 不受影響")
		check(t, !c.SevenDay.Critical(), "25% 不是 critical")
	}
}

func TestSnapshotIncludesExplicitNullMuseQuotaBeforeTheFirstReading(t *testing.T) {
	e := newTestEnv(t)
	raw, err := json.Marshal(e.s.Snapshot([]string{LocalHost, "remote"}))
	if err != nil {
		t.Fatal(err)
	}
	var snapshot struct {
		Kinds map[string]json.RawMessage `json:"kinds"`
	}
	if err := json.Unmarshal(raw, &snapshot); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"muse", "remote/muse"} {
		if got := string(snapshot.Kinds[key]); got != "null" {
			t.Errorf("quota %q = %q, want explicit null", key, got)
		}
	}
}

func TestAReadingNobodyRefreshedForHalfAnHourIsReportedStaleInTheSnapshot(t *testing.T) {
	e := newTestEnv(t)
	w := func() *Window { return wnd(10, nil) }
	old := plainQuota(w(), w(), nil)
	old.UpdatedAt = stampIn(-2 * time.Hour)
	e.s.Set(LocalHost, "claude", old)
	e.s.Set(LocalHost, "claude:cc1", plainQuota(w(), w(), nil))
	edge := plainQuota(w(), w(), nil)
	edge.UpdatedAt = stampIn(-29 * time.Minute)
	e.s.Set(LocalHost, "claude:cc2", edge)
	snap := e.s.Snapshot([]string{LocalHost})
	equal(t, snapshotStale(t, snap, "claude"), any(true), "兩小時沒更新")
	equal(t, snapshotStale(t, snap, "claude:cc1"), any(false), "剛寫的")
	equal(t, snapshotStale(t, snap, "claude:cc2"), any(false), "29 分鐘還在健康節奏的容忍內")
}

func TestAuthoritativeCodexWeekOnlyReadingReplacesCachedWindowsAndHits(t *testing.T) {
	e := newTestEnv(t)
	for _, host := range []string{LocalHost, "mac_builder"} {
		for _, bucket := range []*string{nil, sp("five_hour"), sp("seven_day")} {
			hit := LimitHit{Message: "usage limit", At: "2026-10-12T13:48:00Z", Bucket: bucket}
			old := codexQ("codex-limit-hit", &hit)
			old.UpdatedAt = hit.At
			old.Plan = strp("plus")
			old.FiveHour.UsedPct = 100
			e.s.Set(host, "codex:cx1", old)

			fresh := mustQuota(t, jsonValue(t, `{"rateLimits": {
				"planType": "prolite", "primary": {"usedPercent": 0, "windowDurationMins": 10080}, "secondary": null
			}, "rateLimitResetCredits": {"availableCount": 1, "credits": [{"status": "available", "title": "Full reset"}]}}`))
			fresh.UpdatedAt = "2026-10-12T13:55:00Z"
			e.s.Set(host, "codex:cx1", fresh)
			key := QuotaKey(host, "codex:cx1")
			got := e.get(t, key)
			check(t, got.FiveHour == nil, fmt.Sprintf("%s/%v: absent authoritative window must replace old 100%%", host, bucket))
			check(t, got.LimitHit == nil, fmt.Sprintf("%s/%v: old hit must clear", host, bucket))
			equal(t, got.SevenDay.UsedPct, 0.0, "7d")
			equal(t, *got.ResetCredits.Title, "Full reset", "重置券")
			wire := wireMap(t, got, false)
			check(t, wire["five_hour"] == nil, "five_hour 為 null")
			check(t, wire["limit_hit"] == nil, "limit_hit 為 null")
			sevenWire := wire["seven_day"].(map[string]any)
			equal(t, sevenWire["critical"], any(false), "critical")
			equal(t, sevenWire["low"], any(false), "low")
			check(t, !e.s.RestoreLimitHit(host, "codex:cx1", hit), "舊撞限不種回")

			fresh.SevenDay.UsedPct = 100
			fresh.LimitHit = &LimitHit{Message: "weekly limit", At: "2026-10-12T13:56:00Z"}
			e.s.Set(host, "codex:cx1", fresh)
			fresh.LimitHit = nil
			fresh.UpdatedAt = "2026-10-12T13:57:00Z"
			e.s.Set(host, "codex:cx1", fresh)
			got = e.get(t, key)
			check(t, got.LimitHit != nil, "a full weekly window still blocks")
			wire = wireMap(t, got, false)
			check(t, wire["five_hour"] == nil, "five_hour 仍為 null")
			equal(t, wire["seven_day"].(map[string]any)["critical"], any(true), "週窗 critical")
		}
	}
}

func TestOnlyTheSameHostAndIdentityGrokReadingClearsTheHit(t *testing.T) {
	e := newTestEnv(t)
	now := clock()
	at := now.Add(-2 * time.Hour)
	resets := stampAt(now.Add(4 * 24 * time.Hour))
	hit := LimitHit{Message: "weekly limit", Until: strp(resets), At: stampAt(at), Bucket: sp("seven_day")}
	seed := func(h LimitHit) Quota {
		q := grokReading(stampAt(at), nil, ptrF(100), strp(resets))
		q.Source = "grok-limit-hit"
		q.LimitHit = &h
		return q
	}
	reading := func() Quota { return grokReading(NowString(), nil, ptrF(55), strp(resets)) }
	e.s.Set(LocalHost, "grok", seed(hit))
	check(t, e.get(t, QuotaKey(LocalHost, "grok")).LimitHit != nil, "前提：撞限記下了")

	e.s.Set("mac_builder", "grok", reading())
	e.s.Set(LocalHost, "grok:other", reading())
	for _, key := range []string{QuotaKey("mac_builder", "grok"), QuotaKey(LocalHost, "grok:other")} {
		written := e.get(t, key)
		equal(t, written.SevenDay.UsedPct, 55.0, key)
		check(t, written.LimitHit == nil, key+"：自己沒有撞限")
	}
	check(t, e.get(t, QuotaKey(LocalHost, "grok")).LimitHit != nil, "別的 host／identity 的讀數不清")

	critical := reading()
	critical.SevenDay.UsedPct = 99
	e.s.Set(LocalHost, "grok", critical)
	check(t, e.get(t, QuotaKey(LocalHost, "grok")).LimitHit != nil, "同一把 key 但 critical：不清")

	e.s.Set(LocalHost, "grok", reading())
	check(t, e.get(t, QuotaKey(LocalHost, "grok")).LimitHit == nil, "同 key、同桶、非 critical：清除")
}

func TestAGrokRehitAfterAPercentageClearIsNotClearedByPercentageAgain(t *testing.T) {
	e := newTestEnv(t)
	s := e.s
	key := QuotaKey(LocalHost, "grok")
	mark := s.clearedKey(key)
	resets := stampIn(4 * 24 * time.Hour)
	record := func(at time.Time) Quota {
		q := grokReading(stampAt(at), nil, ptrF(100), strp(resets))
		q.Source = "grok-limit-hit"
		q.LimitHit = &LimitHit{Message: "You hit your weekly limit.", Until: strp(resets), At: stampAt(at), Bucket: sp("seven_day")}
		return q
	}
	reading := func() Quota { return grokReading(NowString(), nil, ptrF(55), strp(resets)) }
	hitOf := func() *LimitHit { return e.get(t, key).LimitHit }
	entry := func() *GrokPctClear {
		s.mu.Lock()
		defer s.mu.Unlock()
		return s.grokClears[mark]
	}
	tick := func() { time.Sleep(5 * time.Millisecond) }

	s.Set(LocalHost, "grok", record(clock().Add(-2*time.Hour)))
	check(t, hitOf() != nil, "前提：撞限記下了")
	tick()
	s.Set(LocalHost, "grok", reading())
	check(t, hitOf() == nil, "第一次：55% 照 #1900 清掉")
	if en := entry(); en == nil || en.Bucket != "seven_day" || en.Rehits != 0 {
		t.Errorf("清掉時記一筆：%+v", en)
	}

	tick()
	s.Set(LocalHost, "grok", record(clock()))
	tick()
	s.Set(LocalHost, "grok", reading())
	check(t, hitOf() != nil, "清掉後又重撞：55% 不再清")
	if en := entry(); en == nil || en.Rehits != 1 {
		t.Errorf("重撞計數應為 1：%+v", en)
	}
	tick()
	s.Set(LocalHost, "grok", reading())
	check(t, hitOf() != nil, "下一份讀數照擋")
	if en := entry(); en == nil || en.Rehits != 1 {
		t.Errorf("同一筆重撞只算一次：%+v", en)
	}

	s.ClearLimitHit(LocalHost, "grok")
	check(t, entry() == nil, "成功回合清掉：紀錄刪掉")
	tick()
	s.Set(LocalHost, "grok", record(clock()))
	tick()
	s.Set(LocalHost, "grok", reading())
	check(t, hitOf() == nil, "成功回合之後再撞：百分比又能清")

	tick()
	s.Set(LocalHost, "grok", record(clock()))
	tick()
	s.Set(LocalHost, "grok", reading())
	hit := hitOf()
	if hit == nil {
		t.Fatal("前提：重撞被擋")
	}
	at := utc(t, hit.At)
	s.mu.Lock()
	s.grokClears[mark].ClearedAt = at.Add(-SevenDayLen - time.Second)
	probe := cloneMarks(s.grokClears)
	s.mu.Unlock()
	probe[mark].ClearedAt = clock().Add(-SevenDayLen + 60*time.Second)
	check(t, !GrokPctClearAllowed(probe, mark, hit, clock()), "窗長之內：不准")
	tick()
	s.Set(LocalHost, "grok", reading())
	check(t, hitOf() == nil, "過了 7 天：紀錄作廢，百分比又能清")

	past := clock().Add(-time.Minute)
	expired := record(past.Add(-time.Hour))
	expired.LimitHit.Until = strp(stampAt(past))
	s.Set(LocalHost, "grok", expired)
	check(t, hitOf() == nil && entry() == nil, "撞限到期：紀錄刪掉")
}

func TestTheGrokPercentageClearTableDoesNotTouchCodexReadings(t *testing.T) {
	e := newTestEnv(t)
	s := e.s
	key := QuotaKey(LocalHost, "codex")
	mark := s.clearedKey(key)
	now := clock()
	hit := LimitHit{
		Message: "You've hit your usage limit.",
		Until:   strp(stampAt(now.Add(4 * 24 * time.Hour))),
		At:      stampAt(now.Add(-time.Hour)),
		Bucket:  sp("seven_day"),
	}
	planted := &GrokPctClear{ClearedAt: now.Add(-2 * time.Hour), Bucket: "seven_day"}
	s.mu.Lock()
	s.grokClears[mark] = planted
	probe := cloneMarks(s.grokClears)
	s.mu.Unlock()
	check(t, !GrokPctClearAllowed(probe, mark, &hit, now), "前提：要是 grok，這筆會被擋下不准清")

	s.Set(LocalHost, "codex", codexQ("codex-limit-hit", &hit))
	check(t, e.get(t, key).LimitHit != nil, "前提：撞限記下了")
	s.Set(LocalHost, "codex", codexQ("codex-app-server", nil))
	check(t, e.get(t, key).LimitHit == nil, "codex 的權威讀數照舊解除")
	s.mu.Lock()
	got := s.grokClears[mark]
	s.mu.Unlock()
	check(t, got == planted, "表沒被碰")
}

func TestARestoredGrokHitIsNotClearedByABootBackfilledReading(t *testing.T) {
	e := newTestEnv(t)
	s := e.s
	key := QuotaKey(LocalHost, "grok")
	now := clock()
	resets := stampAt(now.Add(4 * 24 * time.Hour))
	hit := LimitHit{Message: "You hit your weekly limit.", Until: strp(resets), At: stampAt(now.Add(-2 * time.Hour)), Bucket: sp("seven_day")}
	cached := grokReading(stampAt(now.Add(-time.Minute)), nil, ptrF(55), strp(resets))
	s.persist(key, cached)
	clearQuotas(s)
	e.loadCache(t, s)
	check(t, s.IsStale(key), "前提：開機回填，旗標掛著")
	check(t, s.RestoreLimitHit(LocalHost, "grok", hit), "回填的讀數不准拿來清：撞限種回去")
	equal(t, e.get(t, key).LimitHit, &hit, "種回的撞限")

	editQuota(s, key, func(q *Quota) { q.LimitHit = nil })
	setStale(s, key, false)
	check(t, !s.RestoreLimitHit(LocalHost, "grok", hit), "新讀數：百分比清得掉，不種回")
	s.mu.Lock()
	delete(s.grokClears, s.clearedKey(key))
	s.mu.Unlock()
}

func TestAuthoritativeCodexPlanChangeClearsHitButPartialSourcesPreserveWindows(t *testing.T) {
	e := newTestEnv(t)
	hit := LimitHit{Message: "usage limit", At: "2026-10-12T13:48:00Z"}
	for _, source := range []string{"codex-statusline", "statusline", "claude-usage", "grok-usage", "agy-usage"} {
		old := codexQ("codex-limit-hit", &hit)
		old.UpdatedAt = hit.At
		old.FiveHour.UsedPct = 100
		e.s.Set(LocalHost, "codex", old)
		partial := codexQ(source, nil)
		partial.UpdatedAt = "2026-10-12T13:55:00Z"
		partial.FiveHour = nil
		e.s.Set(LocalHost, "codex", partial)
		got := e.get(t, "codex")
		equal(t, got.FiveHour.UsedPct, 100.0, source)
		check(t, got.LimitHit != nil, source)
	}

	old := codexQ("codex-limit-hit", &hit)
	old.UpdatedAt = "2026-10-12T13:48:00Z"
	old.Plan = strp("plus")
	old.FiveHour.UsedPct = 100
	e.s.Set(LocalHost, "codex", old)
	fresh := codexQ("codex-app-server", nil)
	fresh.UpdatedAt = "2026-10-12T13:55:00Z"
	fresh.Plan = strp("prolite")
	fresh.FiveHour = nil
	fresh.SevenDay.UsedPct = 100
	e.s.Set(LocalHost, "codex", fresh)
	got := e.get(t, "codex")
	check(t, got.LimitHit == nil, "changed plan clears the old hit even if its new weekly window is full")
	check(t, got.Exhausted(SevenDay, utc(t, "2026-10-12T13:55:00Z")), "the new full weekly window still blocks on its own")
}

func TestQuotaCacheSurvivesRestartAsStaleUntilAFreshReadingArrives(t *testing.T) {
	e := newTestEnv(t)
	reading := func(used float64, hit *LimitHit) Quota {
		return Quota{
			FiveHour:  wnd(used, strp("2099-01-01T00:00:00Z")),
			SevenDay:  wnd(20, strp("2099-01-07T00:00:00Z")),
			LimitHit:  hit,
			Plan:      strp("test"),
			UpdatedAt: NowString(),
			Source:    "test",
			Host:      LocalHost,
		}
	}
	e.s.Set(LocalHost, "claude", reading(41, nil))
	restarted := e.restart()
	equal(t, e.loadCache(t, restarted), 1, "重啟後載入一筆")
	equal(t, e.get2(t, restarted, "claude").FiveHour.UsedPct, 41.0, "回填的讀數")
	equal(t, snapshotStale(t, restarted.Snapshot([]string{LocalHost}), "claude"), any(true), "回填的讀數標 stale")

	restarted.Set(LocalHost, "claude", reading(52, nil))
	equal(t, snapshotStale(t, restarted.Snapshot([]string{LocalHost}), "claude"), any(false), "新讀數之後不再 stale")
	equal(t, e.get2(t, restarted, "claude").FiveHour.UsedPct, 52.0, "新讀數")

	expired := reading(99, &LimitHit{Message: "old limit", Until: strp("2000-01-01T00:00:00Z"), At: "1999-12-31T00:00:00Z"})
	raw, err := json.Marshal(expired)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.db.Exec("UPDATE quota_cache SET quota_json = ?, updated_at = ? WHERE key = ?", string(raw), expired.UpdatedAt, "claude"); err != nil {
		t.Fatal(err)
	}
	afterExpiry := e.restart()
	e.loadCache(t, afterExpiry)
	check(t, e.get2(t, afterExpiry, "claude").LimitHit == nil, "重載快取不能復活過期的撞限")
}

func (e *testEnv) get2(t *testing.T, s *Store, key string) Quota {
	t.Helper()
	q, ok := s.Get(key)
	if !ok {
		t.Fatalf("no quota under %q", key)
	}
	return q
}

func TestARestoredLimitHitKeepsItsMomentAndBucketAndMeetsTheReadingAlreadyIn(t *testing.T) {
	e := newTestEnv(t)
	s := e.s
	mins := func(n int) string { return stampIn(time.Duration(n) * time.Minute) }
	hitOf := func(at string, until *string, bucket *string) LimitHit {
		return LimitHit{Message: "You've hit your session limit", Until: until, At: at, Bucket: bucket}
	}
	gotHit := func(key string) *LimitHit {
		q, ok := s.Get(key)
		if !ok {
			return nil
		}
		return q.LimitHit
	}

	original := hitOf(mins(-90), strp(mins(120)), sp("five_hour"))
	check(t, s.RestoreLimitHit(LocalHost, "claude:r1", original), "撞限種進去")
	equal(t, gotHit("claude:r1"), &original, "原樣，不是「現在」撞的")
	equal(t, e.get2(t, s, "claude:r1").Source, HeldSource, "來源")
	check(t, !s.RestoreLimitHit(LocalHost, "claude:r1", hitOf(mins(-90), strp(mins(60)), nil)), "已有更晚的：不蓋")
	check(t, s.RestoreLimitHit(LocalHost, "claude:r1", hitOf(mins(-90), nil, nil)), "黏著的比任何時間都晚")
	check(t, !s.RestoreLimitHit(LocalHost, "claude:r1", hitOf(mins(-90), strp(mins(600)), nil)), "已經黏著：不蓋")
	check(t, !s.RestoreLimitHit(LocalHost, "claude:r2", hitOf(mins(-90), strp(mins(-1)), nil)), "過期的不種")

	reading := func(resets string) Quota {
		return Quota{
			FiveHour:  wnd(3, strp(resets)),
			UpdatedAt: NowString(),
			Source:    "statusline",
			Host:      LocalHost,
		}
	}
	s.Set(LocalHost, "claude:r3", reading(mins(299)))
	check(t, !s.RestoreLimitHit(LocalHost, "claude:r3", hitOf(mins(-90), strp(mins(120)), sp("five_hour"))), "讀數的窗在撞限前就開了：不種回")
	check(t, gotHit("claude:r3") == nil, "不種回")

	resets := mins(30)
	s.Set(LocalHost, "claude:r4", reading(resets))
	check(t, s.RestoreLimitHit(LocalHost, "claude:r4", hitOf(mins(-90), strp(mins(120)), sp("five_hour"))), "撞限種進去")
	h := gotHit("claude:r4")
	if h == nil || h.Until == nil {
		t.Fatal("撞限的 until 應已截短")
	}
	equal(t, *h.Until, resets, "until 截短到窗的重置")
	equal(t, e.get2(t, s, "claude:r4").FiveHour.UsedPct, 3.0, "讀數不動")
}

func TestStoredQuotaUsesRustFloatRoundoff(t *testing.T) {
	e := newTestEnv(t)
	now := NowString()
	data := `{"five_hour":{"used_pct":0.00048699999999999997},"source":"fixture","host":"local","updated_at":"` + now + `"}`
	if _, err := e.db.Exec("INSERT INTO quota_cache (key, quota_json, updated_at) VALUES ('codex', ?, ?)", data, now); err != nil {
		t.Fatal(err)
	}
	restarted := e.restart()
	equal(t, e.loadCache(t, restarted), 1, "stored quota loaded")
	got := e.get2(t, restarted, "codex").FiveHour
	if got == nil || got.UsedPct != 0.000487 {
		t.Fatalf("stored quota did not use Rust float roundoff: %+v", got)
	}
}

func TestCodexCacheEmptyCredits(t *testing.T) {
	for _, legacy := range []bool{false, true} {
		t.Run(fmt.Sprintf("legacyNull=%t", legacy), func(t *testing.T) {
			e := newTestEnv(t)
			q := Quota{FiveHour: wnd(41, nil), UpdatedAt: NowString(), Source: "test", Host: LocalHost, ResetCredits: &ResetCredits{Available: 1}}
			if legacy {
				insertCacheRow(t, e, "codex", q, q.UpdatedAt)
			} else {
				q.ResetCredits.Credits = []ResetCredit{}
				e.s.Set(LocalHost, "codex", q.Clone())
				var credits string
				if err := e.db.QueryRow("SELECT json_type(quota_json, '$.reset_credits.credits') FROM quota_cache WHERE key='codex'").Scan(&credits); err != nil {
					t.Fatal(err)
				}
				equal(t, credits, "array", "saved credits")
			}
			restarted := e.restart()
			equal(t, e.loadCache(t, restarted), 1, "loaded quota")
			got := e.get2(t, restarted, "codex")
			if got.FiveHour == nil || got.FiveHour.UsedPct != 41 || got.ResetCredits == nil || got.ResetCredits.Available != 1 || got.ResetCredits.Credits == nil || len(got.ResetCredits.Credits) != 0 {
				t.Fatalf("unexpected restored quota: %+v credits=%+v", got, got.ResetCredits)
			}
		})
	}
}
