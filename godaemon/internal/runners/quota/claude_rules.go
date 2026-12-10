package quota

import (
	"log/slog"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
)

type ClaudeRuleStore interface {
	SetClaudeQuotaRules(noFiveHour []string, planLabel map[string]string) bool
	SweepNoFiveHour() []string
}

func SyncNoFiveHour(store ClaudeRuleStore, cfg config.QuotaCfg) []string {
	if !store.SetClaudeQuotaRules(cfg.Claude.NoFiveHour, cfg.Claude.PlanLabel) {
		return nil
	}
	swept := store.SweepNoFiveHour()
	slog.Info("[quota.claude] applied", "swept", swept)
	return swept
}
