package schemaguard

import (
	"context"
	"database/sql"
)

func migrate130QuotaSamples(ctx context.Context, tx *sql.Tx) error {
	for _, stmt := range []string{
		`CREATE TABLE quota_samples (
  key TEXT NOT NULL,
  pool TEXT NOT NULL,
  plan TEXT NOT NULL,
  five_used REAL NOT NULL,
  five_resets_at TEXT NOT NULL,
  week_used REAL NOT NULL,
  week_resets_at TEXT NOT NULL,
  at TEXT NOT NULL,
  PRIMARY KEY (key, pool, at)
)`,
		"CREATE INDEX idx_quota_samples_at ON quota_samples(at)",
	} {
		if _, err := tx.ExecContext(ctx, stmt); err != nil {
			return err
		}
	}
	return nil
}
