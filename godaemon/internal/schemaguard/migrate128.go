package schemaguard

import (
	"context"
	"database/sql"
)

func migrate128SchedulesDayDone(ctx context.Context, tx *sql.Tx) error {
	_, err := tx.ExecContext(ctx, "ALTER TABLE schedules ADD COLUMN day_done TEXT")
	return err
}
