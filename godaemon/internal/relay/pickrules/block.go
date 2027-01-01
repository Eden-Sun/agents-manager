package pickrules

import (
	"slices"
	"strings"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
	qm "github.com/Eden-Sun/agents-manager/godaemon/internal/quota"
)

const (
	DropSafetyStop     = "safety_stop"
	DropAccountUnknown = "account_unknown"
)

type BlockReason string

const (
	BlockNone    BlockReason = ""
	BlockQuota   BlockReason = "quota_used_up"
	BlockSafety  BlockReason = "safety_stop"
	BlockDenied  BlockReason = "model_denied"
	BlockUnknown BlockReason = "account_unknown"
)

func ReasonOf(drop string) BlockReason {
	switch drop {
	case DropLimitHit, DropFiveHour, DropSevenDay:
		return BlockQuota
	case DropSafetyStop:
		return BlockSafety
	case DropModelDenied:
		return BlockDenied
	case DropAccountUnknown:
		return BlockUnknown
	}
	return BlockNone
}

type BlockInput struct {
	Kind        string
	Model       string
	Quota       *qm.Quota
	Hit         *qm.LimitHit
	NoFiveHour  bool
	Rule        config.ExecutorRuleFields
	SafetyUntil time.Time
	Now         time.Time
}

func RuleFor(rules []config.ExecutorRuleCfg, key, kind, model string) config.ExecutorRuleFields {
	return ruleFor(rules, key, PoolFor(kind, model), model)
}

func Block(in BlockInput) string {
	if in.Hit != nil {
		return DropLimitHit
	}
	first := in.Rule.Use == config.RuleUseFirst
	if drop := exhaustedWindow(in, first); drop != "" {
		return drop
	}
	if slices.ContainsFunc(in.Rule.DenyModels, func(m string) bool { return sameModel(in.Model, m) }) {
		return DropModelDenied
	}
	if first && in.Now.Before(in.SafetyUntil) {
		return DropSafetyStop
	}
	return ""
}

func exhaustedWindow(in BlockInput, first bool) string {
	if in.Quota == nil {
		return ""
	}
	var model *string
	if in.Model != "" {
		model = &in.Model
	}
	view := qm.PoolView(in.Kind, model, in.Quota)
	full := func(b qm.Bucket, w *qm.Window) bool {
		if !first {
			return view.Exhausted(b, in.Now)
		}
		return weeklyAtZero(w, in.Now) && (w.ResetsAt != nil || view.Exhausted(b, in.Now))
	}
	lower := strings.ToLower(in.Model)
	switch {
	case !in.NoFiveHour && full(qm.FiveHour, view.FiveHour):
		return DropFiveHour
	case full(qm.SevenDay, view.SevenDay):
		return DropSevenDay
	case in.Kind == "claude" && strings.Contains(lower, "fable") && weeklyAtZero(view.UsableWeekly(view.Fable, in.Now), in.Now):
		return DropSevenDay
	case strings.Contains(lower, "argon") && weeklyAtZero(view.UsableWeekly(view.ArgonWeekly, in.Now), in.Now):
		return DropSevenDay
	}
	return ""
}
