package apicap

import (
	"context"
	"database/sql"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
)

type Querier interface {
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

func SpentSince(ctx context.Context, q Querier, provider, since string) (int64, error) {
	var spent int64
	err := q.QueryRowContext(ctx,
		`SELECT COALESCE(SUM(
            CASE WHEN state='recorded' THEN COALESCE(estimated_microusd, 0)
                 WHEN state='reserved' THEN reserved_microusd
                 WHEN state='unknown' THEN COALESCE(estimated_microusd, reserved_microusd)
                 ELSE 0 END
         ), 0)
         FROM api_bot_attempts
         WHERE provider = ? AND created_at >= ? AND state IN ('recorded', 'reserved', 'unknown')`,
		provider, since).Scan(db.StrictDests(&spent)...)
	return spent, err
}

func LimitsOf(b config.APIBotCfg) Limits {
	return Limits{
		TotalCapUSD:                     b.TotalCapUSD,
		TotalCapSince:                   b.TotalCapSince,
		TurnTimeoutSecs:                 b.TurnTimeoutSecs,
		CommandTimeoutSecs:              b.CommandTimeoutSecs,
		MaxAPICallsPerTurn:              b.MaxAPICallsPerTurn,
		AutoLowerEffortTurnCostMicrousd: b.AutoLowerEffortTurnCostMicrousd,
		ClearToolUsesAtInputTokens:      b.ClearToolUsesAtInputTokens,
	}
}
