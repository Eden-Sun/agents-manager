package quota

import (
	"context"

	qm "github.com/Eden-Sun/agents-manager/godaemon/internal/quota"
)

type ClaudeQuotaConfig struct {
	NoFiveHour []string
	PlanLabel  map[string]string
}

type ClaudeSweepDeps interface {
	QuotaConfig(ctx context.Context) ClaudeQuotaConfig
	SweepNoFiveHour(ctx context.Context) []string
}

func SyncNoFiveHour(ctx context.Context, d ClaudeSweepDeps) []string {
	cfg := d.QuotaConfig(ctx)
	if qm.SetClaudeQuotaRules(cfg.NoFiveHour, cfg.PlanLabel) {
		return d.SweepNoFiveHour(ctx)
	}
	return nil
}
