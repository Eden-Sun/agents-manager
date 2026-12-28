package pickrules

import (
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
	}, nil, "")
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
	}, rules, "")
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
	ranked := Rank([]Input{{ID: "x", Key: "a", Pool: "main", Reading: r}}, nil, "")
	if ranked[0].Drop != DropLimitHit {
		t.Fatal(ranked[0].Drop)
	}
	if ranked = Rank([]Input{{ID: "x", Key: "a", Pool: "main", Reading: r, Excluded: "quota_blocked"}}, nil, ""); ranked[0].Drop != "quota_blocked" {
		t.Fatal(ranked[0].Drop)
	}
	if r = ReadingFor("claude", "claude-sonnet-5-6", &q, false, false, now.Add(2*time.Hour)); r.Blocked != "" {
		t.Fatalf("expired: %+v", r)
	}
}
