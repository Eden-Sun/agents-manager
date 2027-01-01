package pickrules

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
	qm "github.com/Eden-Sun/agents-manager/godaemon/internal/quota"
)

func TestAnOldFiveHourReadingWithoutAResetIsNotTheTightestWindow(t *testing.T) {
	observed := qm.FormatTime(now.Add(-6 * time.Hour))
	q := &qm.Quota{FiveHour: &qm.Window{UsedPct: 100, ObservedAt: &observed}, UpdatedAt: qm.FormatTime(now)}
	if got := ReadingFor("claude", "claude-sonnet-5-6", q, false, false, now); got.Known {
		t.Fatalf("%+v", got)
	}
}

func ids(ranked []Eval) string {
	out := ""
	for _, e := range ranked {
		out += e.ID
	}
	return out
}

func TestThePreviewShowsTheLiveOrderOfFirst(t *testing.T) {
	rules := []config.ExecutorRuleCfg{rule("f", config.ExecutorRuleFields{Use: config.RuleUseFirst})}
	in := func(id, key, state string, tie int, track bool) Input {
		return Input{ID: id, Key: key, Pool: config.PoolMain, State: state, Tie: tie, OnTrack: track}
	}
	for name, c := range map[string]struct {
		inputs []Input
		want   string
	}{
		"an unread first pool is first":       {[]Input{in("a", "n", StateIdle, 0, false), in("b", "f", StateIdle, 1, false)}, "ba"},
		"track beats first":                   {[]Input{in("a", "f", StateIdle, 1, false), in("b", "n", StateIdle, 0, true)}, "ba"},
		"a busy first waits behind":           {[]Input{in("a", "f", StateBusy, 1, false), in("b", "n", StateIdle, 0, false)}, "ba"},
		"a stopped first waits behind":        {[]Input{in("a", "f", StateStopped, 1, false), in("b", "n", StateIdle, 0, false)}, "ba"},
		"track goes first with no first pool": {[]Input{in("a", "n", StateIdle, 0, false), in("b", "n", StateIdle, 1, true)}, "ba"},
	} {
		if got := ids(Rank(c.inputs, rules, "", nil)); got != c.want {
			t.Errorf("%s: %s", name, got)
		}
	}
}

func TestAFirstPoolFromAnotherTierRanksAsNotFirst(t *testing.T) {
	rules := []config.ExecutorRuleCfg{rule("f", config.ExecutorRuleFields{Use: config.RuleUseFirst})}
	got := Rank([]Input{{ID: "a", Key: "f", Pool: config.PoolMain, State: StateIdle, Tie: 1, OffTier: true},
		{ID: "b", Key: "n", Pool: config.PoolMain, State: StateIdle}}, rules, "", nil)
	if ids(got) != "ba" || got[1].Class != ClassNormal {
		t.Fatalf("%+v", got)
	}
}

func TestTheRecorderKeepsTheTrack(t *testing.T) {
	path := filepath.Join(t.TempDir(), "picks.jsonl")
	r := &Recorder{
		Rules: func(context.Context) ([]config.ExecutorRuleCfg, error) {
			return []config.ExecutorRuleCfg{rule("f", config.ExecutorRuleFields{Use: config.RuleUseFirst})}, nil
		},
		Quotas: fakeQuotas{}, Now: func() time.Time { return now }, Log: &Log{Path: path},
	}
	r.Record(context.Background(), Request{ProjectID: "p", Target: "t", Actual: "b", Candidates: []Candidate{
		{ID: "a", Kind: "claude", Key: "f", State: StateIdle}, {ID: "b", Kind: "claude", Key: "n", State: StateIdle, Tie: 1, OnTrack: true}}})
	rows, err := (&Log{Path: path}).Rows()
	if err != nil || len(rows) != 1 || rows[0].Choice != "b" {
		t.Fatalf("%+v %v", rows, err)
	}
}

func TestTheRecorderKeepsOffTier(t *testing.T) {
	path := filepath.Join(t.TempDir(), "picks.jsonl")
	r := &Recorder{
		Rules: func(context.Context) ([]config.ExecutorRuleCfg, error) {
			return []config.ExecutorRuleCfg{rule("f", config.ExecutorRuleFields{Use: config.RuleUseFirst})}, nil
		},
		Quotas: fakeQuotas{}, Now: func() time.Time { return now }, Log: &Log{Path: path},
	}
	r.Record(context.Background(), Request{ProjectID: "p", Target: "t", Actual: "b", Candidates: []Candidate{
		{ID: "a", Kind: "claude", Key: "f", State: StateIdle, Tie: 1, OffTier: true}, {ID: "b", Kind: "claude", Key: "n", State: StateIdle}}})
	rows, err := (&Log{Path: path}).Rows()
	if err != nil || len(rows) != 1 || rows[0].Choice != "b" {
		t.Fatalf("%+v %v", rows, err)
	}
}
