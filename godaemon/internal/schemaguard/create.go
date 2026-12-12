package schemaguard

import (
	"context"
	"database/sql"
	"fmt"
)

func CreateFresh(ctx context.Context, tx *sql.Tx) error {
	if _, err := tx.ExecContext(ctx, freshSQL); err != nil {
		return err
	}
	_, err := tx.ExecContext(ctx, fmt.Sprintf("PRAGMA user_version = %d", PinnedVersion))
	return err
}
