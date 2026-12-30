package pickrules

import (
	"context"
	"math"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
	qm "github.com/Eden-Sun/agents-manager/godaemon/internal/quota"
)

func TestIdleBeatsABetterScoreOnlyInsideAClass(t *testing.T) {
	hours := 1.0
	good := Reading{Known: true, LeftPct: 90, HoursToReset: &hours}
	poor := Reading{Known: true, LeftPct: 5, HoursToReset: &hours}
	ranked := Rank([]Input{
		{ID: "busy-good", Key: "a", Pool: "main", State: StateBusy, Reading: good},
		{ID: "idle-poor", Key: "a", Pool: "main", State: StateIdle, Reading: poor},
		{ID: "idle-unknown", Key: "a", Pool: "main", State: StateIdle},
	}, nil, "", nil)
	if got := ranked[0].ID + "," + ranked[1].ID + "," + ranked[2].ID; got != "idle-poor,idle-unknown,busy-good" {
		t.Fatal(got)
	}
	if _, ok := IdleAlternative(ranked); ok {
		t.Fatal("an idle choice has no alternative")
	}
	rules := []config.ExecutorRuleCfg{{Key: "spare", Pool: "main", Fields: config.ExecutorRuleFields{Use: config.RuleUseSparing}}}
	ranked = Rank([]Input{
		{ID: "idle-sparing", Key: "spare", Pool: "main", State: StateIdle, Reading: good},
		{ID: "busy-normal", Key: "a", Pool: "main", State: StateBusy, Reading: poor},
	}, rules, "", nil)
	best, _ := Choice(ranked)
	other, ok := IdleAlternative(ranked)
	if best.ID != "busy-normal" || !ok || other.ID != "idle-sparing" {
		t.Fatal(best.ID, other.ID, ok)
	}
}

func TestAnExhaustedFiveHourWindowOrALimitHitDropsTheCandidate(t *testing.T) {
	now := time.Date(2026, 12, 28, 10, 0, 0, 0, time.UTC)
	later := now.Add(time.Hour).Format(time.RFC3339)
	quota := func() qm.Quota {
		return qm.Quota{UpdatedAt: now.Format(time.RFC3339), FiveHour: &qm.Window{UsedPct: 100, ResetsAt: &later}, SevenDay: &qm.Window{UsedPct: 10, ResetsAt: &later}}
	}
	q := quota()
	if r := ReadingFor("claude", "claude-sonnet-5-6", &q, false, false, now); r.Blocked != DropFiveHour || !r.Known || r.LeftPct != 90 {
		t.Fatalf("%+v", r)
	}
	if r := ReadingFor("claude", "claude-sonnet-5-6", &q, true, false, now); r.Blocked != DropFiveHour || r.Known {
		t.Fatalf("stale: %+v", r)
	}
	if r := ReadingFor("claude", "claude-sonnet-5-6", &q, false, true, now); r.Blocked != "" {
		t.Fatalf("no five hour window: %+v", r)
	}
	q.FiveHour.UsedPct = 0
	q.LimitHit = &qm.LimitHit{Until: &later, At: now.Format(time.RFC3339)}
	r := ReadingFor("claude", "claude-sonnet-5-6", &q, false, false, now)
	ranked := Rank([]Input{{ID: "x", Key: "a", Pool: "main", Reading: r}}, nil, "", nil)
	if ranked[0].Drop != DropLimitHit {
		t.Fatal(ranked[0].Drop)
	}
	if ranked = Rank([]Input{{ID: "x", Key: "a", Pool: "main", Reading: r, Excluded: ExcludedDisabled}}, nil, "", nil); ranked[0].Drop != ExcludedDisabled {
		t.Fatal(ranked[0].Drop)
	}
	if r = ReadingFor("claude", "claude-sonnet-5-6", &q, false, false, now.Add(2*time.Hour)); r.Blocked != "" {
		t.Fatalf("expired: %+v", r)
	}
}

func TestAnExhaustedSevenDayWindowDropsTheCandidateEvenWhenFirst(t *testing.T) {
	now := time.Date(2026, 12, 28, 10, 0, 0, 0, time.UTC)
	later := now.Add(time.Hour).Format(time.RFC3339)
	past := now.Add(-time.Hour).Format(time.RFC3339)
	quota := func(resets string) qm.Quota {
		return qm.Quota{UpdatedAt: now.Format(time.RFC3339), FiveHour: &qm.Window{UsedPct: 10, ResetsAt: &later}, SevenDay: &qm.Window{UsedPct: 100, ResetsAt: &resets}}
	}
	first := []config.ExecutorRuleCfg{{Key: "a", Pool: "main", Fields: config.ExecutorRuleFields{Use: config.RuleUseFirst}}}
	q := quota(later)
	r := ReadingFor("claude", "claude-sonnet-5-6", &q, false, false, now)
	if r.Blocked != DropSevenDay || !r.Known || r.LeftPct != 0 {
		t.Fatalf("%+v", r)
	}
	if ranked := Rank([]Input{{ID: "x", Key: "a", Pool: "main", Reading: r}}, first, "", nil); ranked[0].Drop != "seven_day_exhausted" {
		t.Fatal(ranked[0].Drop)
	}
	stale := ReadingFor("claude", "claude-sonnet-5-6", &q, true, false, now)
	if stale.Blocked != DropSevenDay || stale.Known {
		t.Fatalf("stale: %+v", stale)
	}
	q = quota(past)
	if r := ReadingFor("claude", "claude-sonnet-5-6", &q, false, false, now); r.Blocked == DropSevenDay {
		t.Fatalf("reset passed: %+v", r)
	}
}

func TestAWeeklyWindowDropsOnlyAtZeroRemaining(t *testing.T) {
	now := time.Date(2026, 12, 28, 10, 0, 0, 0, time.UTC)
	later := now.Add(time.Hour).Format(time.RFC3339)
	quota := func(weekly float64) qm.Quota {
		return qm.Quota{UpdatedAt: now.Format(time.RFC3339), FiveHour: &qm.Window{UsedPct: 10, ResetsAt: &later}, SevenDay: &qm.Window{UsedPct: weekly, ResetsAt: &later}}
	}
	q := quota(96)
	if r := ReadingFor("claude", "claude-sonnet-5-6", &q, false, false, now); r.Blocked != "" || !r.Known || r.LeftPct != 4 {
		t.Fatalf("96%% used must stay pickable with 4%% left: %+v", r)
	}
	q = quota(100)
	if r := ReadingFor("claude", "claude-sonnet-5-6", &q, false, false, now); r.Blocked != DropSevenDay || r.LeftPct != 0 {
		t.Fatalf("100%% used must drop: %+v", r)
	}
	q = quota(100)
	if r := ReadingFor("claude", "claude-sonnet-5-6", &q, true, false, now); r.Blocked != DropSevenDay {
		t.Fatalf("stale 100%% must still drop: %+v", r)
	}
	q = quota(100)
	q.SevenDay.UsedPct = math.NaN()
	if r := ReadingFor("claude", "claude-sonnet-5-6", &q, false, false, now); r.Blocked != "" {
		t.Fatalf("NaN must not drop: %+v", r)
	}
}

func TestAFableOrArgonWeeklyWindowDropsOnlyItsOwnModel(t *testing.T) {
	now := time.Date(2026, 12, 28, 10, 0, 0, 0, time.UTC)
	later := now.Add(time.Hour).Format(time.RFC3339)
	q := qm.Quota{
		UpdatedAt:   now.Format(time.RFC3339),
		FiveHour:    &qm.Window{UsedPct: 10, ResetsAt: &later},
		SevenDay:    &qm.Window{UsedPct: 10, ResetsAt: &later},
		Fable:       &qm.Window{UsedPct: 100, ResetsAt: &later},
		ArgonWeekly: &qm.Window{UsedPct: 100, ResetsAt: &later},
	}
	if r := ReadingFor("claude", "claude-fable-5-2", &q, false, false, now); r.Blocked != DropSevenDay {
		t.Fatalf("fable at 100%% must drop the fable model: %+v", r)
	}
	if r := ReadingFor("claude", "claude-sonnet-5-6", &q, false, false, now); r.Blocked != "" {
		t.Fatalf("fable window must not touch sonnet: %+v", r)
	}
	if r := ReadingFor("agy", "argon-3", &q, false, false, now); r.Blocked != DropSevenDay {
		t.Fatalf("argon at 100%% must drop the argon model: %+v", r)
	}
	if r := ReadingFor("agy", "gemini-3.8-flash", &q, false, false, now); r.Blocked != "" {
		t.Fatalf("argon window must not touch gemini: %+v", r)
	}
}

func TestAgyClaudeGPTWeeklyExhaustionDropsOnlyThatPool(t *testing.T) {
	now := time.Date(2026, 12, 28, 10, 0, 0, 0, time.UTC)
	later := now.Add(time.Hour).Format(time.RFC3339)
	q := qm.Quota{
		UpdatedAt:         now.Format(time.RFC3339),
		FiveHour:          &qm.Window{UsedPct: 10, ResetsAt: &later},
		SevenDay:          &qm.Window{UsedPct: 10, ResetsAt: &later},
		ClaudeGPTFiveHour: &qm.Window{UsedPct: 10, ResetsAt: &later},
		ClaudeGPTWeekly:   &qm.Window{UsedPct: 100, ResetsAt: &later},
	}
	claude := ReadingFor("agy", "claude-sonnet-5-6", &q, false, false, now)
	gemini := ReadingFor("agy", "gemini-3.8-flash", &q, false, false, now)
	ranked := Rank([]Input{
		{ID: "agy-sonnet", Key: "agy", Pool: PoolFor("agy", "claude-sonnet-5-6"), Model: "claude-sonnet-5-6", Reading: claude},
		{ID: "agy-gemini", Key: "agy", Pool: PoolFor("agy", "gemini-3.8-flash"), Model: "gemini-3.8-flash", Reading: gemini},
	}, nil, "", nil)
	byID := map[string]Eval{}
	for _, e := range ranked {
		byID[e.ID] = e
	}
	if byID["agy-sonnet"].Drop != DropSevenDay || byID["agy-sonnet"].Pool != config.PoolClaudeGPT {
		t.Fatalf("%+v", byID["agy-sonnet"])
	}
	if byID["agy-gemini"].Drop != "" || gemini.Blocked != "" {
		t.Fatalf("%+v", byID["agy-gemini"])
	}
}

func TestIdleComesFirstWhateverTheBusyOnesReading(t *testing.T) {
	ten, fifty := 10.0, 50.0
	busy := Input{ID: "busy", Key: "a", Pool: "main", State: StateBusy, Reading: Reading{Known: true, LeftPct: 50, HoursToReset: &ten}}
	for name, reading := range map[string]Reading{
		"worse score":   {Known: true, LeftPct: 50, HoursToReset: &fifty},
		"unknown":       {},
		"no reset time": {Known: true, LeftPct: 50},
	} {
		ranked := Rank([]Input{busy, {ID: "idle", Key: "a", Pool: "main", State: StateIdle, Tie: 1, Reading: reading}}, nil, "", nil)
		if ranked[0].ID != "idle" {
			t.Error(name, ranked[0].ID)
		}
	}
}

func TestAUsedUpWindowNamesItselfOverAQuotaOrEligibilityExclusion(t *testing.T) {
	for excluded, want := range map[string]string{
		ExcludedQuota: DropLimitHit, ExcludedNotEligible: DropLimitHit, "": DropLimitHit,
		ExcludedDisabled: ExcludedDisabled, ExcludedNotAllowed: ExcludedNotAllowed,
	} {
		ranked := Rank([]Input{{ID: "x", Key: "a", Pool: "main", Excluded: excluded, Reading: Reading{Blocked: DropLimitHit}}}, nil, "", nil)
		if ranked[0].Drop != want {
			t.Error(excluded, ranked[0].Drop)
		}
	}
}

func TestTheRowRecordsTheIdleAlternativeAndTheHardTaskChoiceWithItsOwnID(t *testing.T) {
	rules := []config.ExecutorRuleCfg{
		{Key: "spare", Pool: "main", Fields: config.ExecutorRuleFields{Use: config.RuleUseSparing}},
		{Key: "small", Pool: "main", Fields: config.ExecutorRuleFields{SmallTasksOnly: true}},
	}
	log := &Log{Path: t.TempDir() + "/picks.jsonl"}
	r := &Recorder{
		Rules:  func(context.Context) ([]config.ExecutorRuleCfg, error) { return rules, nil },
		Quotas: noQuotas{}, Now: time.Now, Log: log,
	}
	before := time.Now().UnixMilli()
	r.Record(context.Background(), Request{Candidates: []Candidate{
		{ID: "busy-small", Key: "small", State: StateBusy},
		{ID: "idle-spare", Key: "spare", State: StateIdle, Tie: 1},
	}})
	rows, err := log.Rows()
	if err != nil || len(rows) != 1 {
		t.Fatal(rows, err)
	}
	row := rows[0]
	if row.Choice != "busy-small" || row.IdleAlt != "idle-spare" || row.HardChoice == nil || *row.HardChoice != "idle-spare" || row.ID < before {
		t.Fatalf("%+v", row)
	}
}

type noQuotas struct{}

func (noQuotas) Get(string) (qm.Quota, bool) { return qm.Quota{}, false }
func (noQuotas) IsStale(string) bool         { return false }
func (noQuotas) NoFiveHour(string) bool      { return false }
