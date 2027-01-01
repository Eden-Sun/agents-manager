package pickrules

import (
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
	qm "github.com/Eden-Sun/agents-manager/godaemon/internal/quota"
)

func TestAFullModelWeekWithoutAResetExpiresLikeTheWeeklyReading(t *testing.T) {
	for model, quota := range map[string]func(*qm.Window) *qm.Quota{
		"claude-fable-5-2": func(w *qm.Window) *qm.Quota { return &qm.Quota{Fable: w, UpdatedAt: *w.ObservedAt} },
		"claude-argon-1":   func(w *qm.Window) *qm.Quota { return &qm.Quota{ArgonWeekly: w, UpdatedAt: *w.ObservedAt} },
	} {
		for days, blocked := range map[int]bool{6: true, 8: false} {
			observed := qm.FormatTime(now.Add(-time.Duration(days) * 24 * time.Hour))
			q := quota(&qm.Window{UsedPct: 100, ObservedAt: &observed})
			for _, use := range []string{"", config.RuleUseFirst} {
				got := Block(BlockInput{Kind: "claude", Model: model, Quota: q, Rule: config.ExecutorRuleFields{Use: use}, Now: now})
				if (got == DropSevenDay) != blocked {
					t.Errorf("live %s use=%q %d days: %q", model, use, days, got)
				}
			}
			if got := ReadingFor("claude", model, q, false, false, now).Blocked; (got == DropSevenDay) != blocked {
				t.Errorf("preview %s %d days: %q", model, days, got)
			}
		}
	}
}

func TestAnExpiredModelWeekDoesNotCountAgainstTheReserve(t *testing.T) {
	observed := qm.FormatTime(now.Add(-8 * 24 * time.Hour))
	w := &qm.Window{UsedPct: 100, ObservedAt: &observed}
	for model, q := range map[string]*qm.Quota{
		"claude-fable-5-2": {Fable: w, UpdatedAt: qm.FormatTime(now)},
		"claude-argon-1":   {ArgonWeekly: w, UpdatedAt: qm.FormatTime(now)},
	} {
		reading := ReadingFor("claude", model, q, false, false, now)
		got := Rank([]Input{{ID: "a", Key: "claude", Pool: config.PoolMain, Model: model, Reading: reading}},
			[]config.ExecutorRuleCfg{rule("claude", config.ExecutorRuleFields{ReservePct: 10})}, "", nil)
		if got[0].Drop != "" {
			t.Errorf("%s: %q", model, got[0].Drop)
		}
	}
}
