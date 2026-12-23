package schemaguard

import (
	"context"
	"database/sql"
)

var indexes127 = []string{
	"CREATE INDEX judge_shadow_assignment ON judge_shadow(assignment_id)",
	"CREATE INDEX judge_shadow_at ON judge_shadow(at)",
	"CREATE INDEX judge_shadow_bot_verdict_at ON judge_shadow(bot_id, regex_verdict, at)",
	"CREATE INDEX judge_shadow_run_verdict ON judge_shadow(run_id, regex_verdict)",
	"CREATE INDEX runs_bot_started ON runs(bot_id, started_at)",
}

func migrate127HistoryIndexes(ctx context.Context, tx *sql.Tx) error {
	for _, stmt := range indexes127 {
		if _, err := tx.ExecContext(ctx, stmt); err != nil {
			return err
		}
	}
	return nil
}
