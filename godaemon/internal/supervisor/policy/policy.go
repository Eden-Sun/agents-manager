package policy

import (
	"fmt"
	"strings"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/quota"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/rstime"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisor/store"
)

const (
	FableMinRemainingPct    = 5.0
	FableReturnRemainingPct = 20.0
)

type DecisionKind int

const (
	DecisionKeep DecisionKind = iota
	DecisionWaitQuota
	DecisionResume
	DecisionSwitchTo
	DecisionDefer
)

type Decision struct {
	Kind    DecisionKind
	Model   string
	Reason  string
	ResetAt *string
}

func Past(iso string, now time.Time) bool {
	t, ok := rstime.ParseRFC3339(iso)
	if !ok {
		return true
	}
	return t.Compare(rstime.Time{Instant: now}) <= 0
}

func CmpTS(a, b string) int {
	ta, okA := rstime.ParseRFC3339(a)
	tb, okB := rstime.ParseRFC3339(b)
	if okA && okB {
		return ta.Compare(tb)
	}
	return strings.Compare(a, b)
}

func SameInstant(a, b *string) bool {
	switch {
	case a == nil && b == nil:
		return true
	case a != nil && b != nil:
		return CmpTS(*a, *b) == 0
	}
	return false
}

func effectiveRemaining(w *quota.Window, now time.Time) float64 {
	if w.ResetPassed(now) {
		return 100
	}
	r := 100 - w.UsedPct
	if r < 0 {
		return 0
	}
	return r
}

func cooldownOver(s store.Supervisor, now time.Time) bool {
	return s.CooldownUntil == nil || Past(*s.CooldownUntil, now)
}

func Decide(s store.Supervisor, q *quota.Quota, liveness string, now time.Time) Decision {
	if s.BotID == nil {
		return Decision{Kind: DecisionKeep}
	}
	if q == nil {
		if s.Status == "waiting_quota" && s.QuotaResetAt != nil && Past(*s.QuotaResetAt, now) {
			return Decision{Kind: DecisionResume}
		}
		return Decision{Kind: DecisionKeep}
	}

	var critical []*quota.Window
	for _, b := range []quota.Bucket{quota.FiveHour, quota.SevenDay} {
		if !q.Exhausted(b, now) {
			continue
		}
		if w := q.UsableWindow(b, now); w != nil {
			critical = append(critical, w)
		}
	}
	if len(critical) > 0 {
		var resetAt *string
		for _, w := range critical {
			if w.ResetsAt == nil {
				continue
			}
			if resetAt == nil || CmpTS(*w.ResetsAt, *resetAt) < 0 {
				resetAt = w.ResetsAt
			}
		}
		if s.Status == "waiting_quota" && SameInstant(s.QuotaResetAt, resetAt) {
			return Decision{Kind: DecisionKeep}
		}
		return Decision{Kind: DecisionWaitQuota, ResetAt: resetAt}
	}
	if s.Status == "waiting_quota" {
		budgetSpent := s.FallbackTries >= 1 && !cooldownOver(s, now)
		resetPassed := s.QuotaResetAt == nil || Past(*s.QuotaResetAt, now)
		if budgetSpent && !resetPassed {
			return Decision{Kind: DecisionKeep}
		}
		return Decision{Kind: DecisionResume}
	}

	if s.ActiveModel != "fable" && s.ActiveModel != "opus" {
		return Decision{Kind: DecisionKeep}
	}
	idle := liveness == "idle" || liveness == "stopped"
	fable := q.UsableWindow(quota.Fable, now)
	if s.ActiveModel == "fable" {
		if fable == nil || effectiveRemaining(fable, now) >= FableMinRemainingPct {
			return Decision{Kind: DecisionKeep}
		}
		if !idle {
			return Decision{Kind: DecisionDefer, Model: "opus"}
		}
		return Decision{
			Kind:    DecisionSwitchTo,
			Model:   "opus",
			Reason:  fmt.Sprintf("fable 剩餘額度低於 %.0f%%", FableMinRemainingPct),
			ResetAt: fable.ResetsAt,
		}
	}
	if fable == nil || effectiveRemaining(fable, now) < FableReturnRemainingPct || !cooldownOver(s, now) {
		return Decision{Kind: DecisionKeep}
	}
	if !idle {
		return Decision{Kind: DecisionDefer, Model: "fable"}
	}
	reason := fmt.Sprintf("fable 剩餘額度回到 %.0f%%", effectiveRemaining(fable, now))
	if fable.ResetPassed(now) {
		reason = "fable 週額度已重置"
	}
	return Decision{Kind: DecisionSwitchTo, Model: "fable", Reason: reason}
}
