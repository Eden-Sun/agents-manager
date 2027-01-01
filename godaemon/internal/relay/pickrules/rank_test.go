package pickrules

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
	qm "github.com/Eden-Sun/agents-manager/godaemon/internal/quota"
)

var now = time.Date(2026, 9, 2, 12, 0, 0, 0, time.UTC)

func known(left, hours float64) Reading {
	return Reading{Known: true, LeftPct: left, HoursToReset: &hours}
}

func in(id, key string, tie int, r Reading) Input {
	return Input{ID: id, Key: key, Pool: config.PoolMain, Model: "claude-sonnet-5", Tie: tie, Reading: r}
}

func rule(key string, f config.ExecutorRuleFields) config.ExecutorRuleCfg {
	return config.ExecutorRuleCfg{Key: key, Pool: config.PoolMain, Fields: f}
}

func describe(out []Eval) string {
	parts := make([]string, len(out))
	for i, e := range out {
		parts[i] = e.ID
		if e.Drop != "" {
			parts[i] += "!" + e.Drop
		}
	}
	return strings.Join(parts, " ")
}

func TestRank(t *testing.T) {
	a := in("a", "claude:cc0", 0, known(50, 100))
	b := in("b", "claude:cc1", 1, known(40, 10))
	luna := in("l", "claude:cc0", 2, known(50, 20))
	luna.Model = "claude-haiku-5"
	soon := in("s", "claude:cc0", 0, known(50, 20))
	near := config.ExecutorNearReset{Hours: 24, MinLeftPct: 10, Model: "haiku"}
	for _, tc := range []struct {
		name  string
		in    []Input
		rules []config.ExecutorRuleCfg
		size  string
		want  string
	}{
		{"left per hour wins", []Input{a, b}, nil, "", "b a"},
		{"first beats a better score", []Input{a, b}, []config.ExecutorRuleCfg{rule("claude:cc0", config.ExecutorRuleFields{Use: "first"})}, "", "a b"},
		{"sparing goes last", []Input{a, b}, []config.ExecutorRuleCfg{rule("claude:cc1", config.ExecutorRuleFields{Use: "sparing"})}, "", "a b"},
		{"never is dropped", []Input{a, b}, []config.ExecutorRuleCfg{rule("claude:cc1", config.ExecutorRuleFields{Use: "never"})}, "", "a b!never"},
		{"reserve is inclusive", []Input{a, b}, []config.ExecutorRuleCfg{rule("claude:cc1", config.ExecutorRuleFields{ReservePct: 40})}, "", "a b!under_reserve"},
		{"denied family", []Input{a, luna}, []config.ExecutorRuleCfg{rule("claude:cc0", config.ExecutorRuleFields{DenyModels: []string{"haiku"}})}, "", "a l!model_denied"},
		{"preferred model on an equal score", []Input{soon, luna}, []config.ExecutorRuleCfg{rule("claude:cc0", config.ExecutorRuleFields{PreferModel: "haiku"})}, "", "l s"},
		{"near reset lifts only the named model", []Input{b, soon, luna}, []config.ExecutorRuleCfg{rule("claude:cc0", config.ExecutorRuleFields{Use: "sparing", NearReset: &near})}, "", "l b s"},
		{"near reset without that model lifts the account", []Input{b, soon}, []config.ExecutorRuleCfg{rule("claude:cc0", config.ExecutorRuleFields{NearReset: &near})}, "", "s b"},
		{"near reset too far away", []Input{a, b}, []config.ExecutorRuleCfg{rule("claude:cc0", config.ExecutorRuleFields{NearReset: &near})}, "", "b a"},
		{"equal score keeps today's order", []Input{in("z", "claude:cc0", 0, known(50, 20)), in("a", "claude:cc0", 1, known(50, 20))}, nil, "", "z a"},
		{"an unread first pool is still first and has no reserve", []Input{in("u", "claude:cc9", 0, Reading{}), a},
			[]config.ExecutorRuleCfg{rule("claude:cc9", config.ExecutorRuleFields{Use: "first", ReservePct: 90, NearReset: &near})}, "", "u a"},
		{"unknown reading still honours never", []Input{in("u", "claude:cc9", 0, Reading{}), a}, []config.ExecutorRuleCfg{rule("claude:cc9", config.ExecutorRuleFields{Use: "never"})}, "", "a u!never"},
		{"small only drops on a hard task", []Input{a, b}, []config.ExecutorRuleCfg{rule("claude:cc1", config.ExecutorRuleFields{SmallTasksOnly: true})}, SizeHard, "a b!small_tasks_only"},
		{"small only is ignored when the size is unknown", []Input{a, b}, []config.ExecutorRuleCfg{rule("claude:cc1", config.ExecutorRuleFields{SmallTasksOnly: true})}, "", "b a"},
		{"another pool's rule does not apply", []Input{a, b}, []config.ExecutorRuleCfg{{Key: "claude:cc1", Pool: config.PoolClaudeGPT, Fields: config.ExecutorRuleFields{Use: "never"}}}, "", "b a"},
		{"an invalid rule is ignored", []Input{a, b}, []config.ExecutorRuleCfg{{Key: "claude:cc1", Pool: "bogus", Fields: config.ExecutorRuleFields{Use: "never"}}, rule("claude:cc1", config.ExecutorRuleFields{Use: "shred"})}, "", "b a"},
		{"excluded stays dropped", []Input{a, {ID: "x", Key: "claude:cc1", Pool: "main", Excluded: "disabled"}}, nil, "", "a x!disabled"},
	} {
		if got := describe(Rank(slices.Clone(tc.in), tc.rules, tc.size, nil)); got != tc.want {
			t.Errorf("%s: got %q want %q", tc.name, got, tc.want)
		}
	}
}

func TestChoiceIsEmptyWhenEverythingIsDropped(t *testing.T) {
	out := Rank([]Input{in("a", "claude", 0, Reading{})}, []config.ExecutorRuleCfg{rule("claude", config.ExecutorRuleFields{Use: "never"})}, "", nil)
	if _, ok := Choice(out); ok {
		t.Fatal(out)
	}
}

func TestReadingFor(t *testing.T) {
	at := func(d time.Duration) *string { s := now.Add(d).Format(time.RFC3339); return &s }
	q := qm.Quota{UpdatedAt: *at(-time.Minute),
		FiveHour: &qm.Window{UsedPct: 90, ResetsAt: at(time.Hour)},
		SevenDay: &qm.Window{UsedPct: 30, ResetsAt: at(48 * time.Hour)},
		Fable:    &qm.Window{UsedPct: 80, ResetsAt: at(24 * time.Hour)}}
	r := ReadingFor("claude", "claude-sonnet-5", &q, false, false, now)
	if !r.Known || r.LeftPct != 70 || *r.HoursToReset != 48 {
		t.Fatalf("%+v", r)
	}
	if r := ReadingFor("claude", "claude-fable-5", &q, false, false, now); r.LeftPct != 20 || *r.HoursToReset != 24 {
		t.Fatalf("%+v", r)
	}
	for name, got := range map[string]Reading{
		"stale flag": ReadingFor("claude", "", &q, true, false, now),
		"old":        ReadingFor("claude", "", &q, false, false, now.Add(2*time.Hour)),
		"absent":     ReadingFor("claude", "", nil, false, false, now),
		"no windows": ReadingFor("claude", "", &qm.Quota{UpdatedAt: q.UpdatedAt}, false, false, now),
		"reset passed": ReadingFor("claude", "", &qm.Quota{UpdatedAt: q.UpdatedAt,
			SevenDay: &qm.Window{UsedPct: 99, ResetsAt: at(-time.Hour), ObservedAt: at(-2 * time.Hour)}}, false, false, now),
	} {
		if got.Known {
			t.Errorf("%s: %+v", name, got)
		}
	}
	agy := qm.Quota{UpdatedAt: q.UpdatedAt, SevenDay: &qm.Window{UsedPct: 10}, ClaudeGPTWeekly: &qm.Window{UsedPct: 75}}
	if r := ReadingFor("agy", "claude-sonnet-5", &agy, false, false, now); r.LeftPct != 25 || r.HoursToReset != nil {
		t.Fatalf("%+v", r)
	}
	if PoolFor("agy", "claude-sonnet-5") != "claude_gpt" || PoolFor("agy", "gemini-3") != "main" || PoolFor("claude", "claude-opus-5") != "main" {
		t.Fatal("pool mapping")
	}
}
