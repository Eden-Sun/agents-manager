package quota

import (
	"context"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/rstime"
)

func kickTS(t time.Time) string {
	return rstime.Time{Instant: t.UTC()}.ISOMillis()
}

func LoadKickRow(ctx context.Context, q db.CoreConn, key, resetsAt string) (*KickRow, error) {
	rows, err := q.QueryContext(ctx, `SELECT state, attempts, updated_at FROM agy_kickstarts WHERE quota_key = ? AND resets_at = ?`, key, resetsAt)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	if !rows.Next() {
		return nil, rows.Err()
	}
	var state, updated string
	var attempts int64
	if err := rows.Scan(db.StrictDests(&state, &attempts, &updated)...); err != nil {
		return nil, err
	}
	at, ok := parseRFC3339(updated)
	if !ok {
		return nil, nil
	}
	return &KickRow{State: state, Attempts: attempts, UpdatedAt: at}, rows.Err()
}

func ClaimKickstart(ctx context.Context, q db.CoreConn, key, resetsAt string, prev int64, now time.Time) (bool, error) {
	res, err := q.ExecContext(ctx, `INSERT INTO agy_kickstarts (quota_key, resets_at, state, attempts, last_error, updated_at) VALUES (?, ?, 'pending', 1, NULL, ?)
         ON CONFLICT(quota_key, resets_at) DO UPDATE SET attempts = agy_kickstarts.attempts + 1, updated_at = excluded.updated_at
         WHERE agy_kickstarts.state = 'pending' AND agy_kickstarts.attempts = ?`, key, resetsAt, kickTS(now), prev)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, err
	}
	return n == 1, nil
}

func SettleKickstart(ctx context.Context, q db.CoreConn, key, resetsAt, state string, errMsg *string, now time.Time) error {
	_, err := q.ExecContext(ctx, `UPDATE agy_kickstarts SET state = ?, last_error = ?, updated_at = ? WHERE quota_key = ? AND resets_at = ?`, state, errMsg, kickTS(now), key, resetsAt)
	return err
}

func PruneKickstarts(ctx context.Context, q db.CoreConn, now time.Time) error {
	_, err := q.ExecContext(ctx, `DELETE FROM agy_kickstarts WHERE updated_at < ?`, kickTS(now.Add(-KickKeep)))
	return err
}
