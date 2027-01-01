package pickrules

import (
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
		"an unread first pool is first": {[]Input{in("a", "n", StateIdle, 0, false), in("b", "f", StateIdle, 1, false)}, "ba"},
		"track beats first":             {[]Input{in("a", "f", StateIdle, 1, false), in("b", "n", StateIdle, 0, true)}, "ba"},
		"a busy first waits behind":     {[]Input{in("a", "f", StateBusy, 1, false), in("b", "n", StateIdle, 0, false)}, "ba"},
		"a stopped first waits behind":  {[]Input{in("a", "f", StateStopped, 1, false), in("b", "n", StateIdle, 0, false)}, "ba"},
	} {
		if got := ids(Rank(c.inputs, rules, "", nil)); got != c.want {
			t.Errorf("%s: %s", name, got)
		}
	}
}
