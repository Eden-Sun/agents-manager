package store

import (
	"context"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
)

const (
	coalesceHealth = `SELECT id FROM supervisor_inbox WHERE state='pending' AND kind='health_changed'
            AND notify_turn_id IS NULL AND delivered_at IS NULL
          ORDER BY created_at DESC, rowid DESC`
	coalesceFlaps = `SELECT o.id, r.id FROM supervisor_inbox o
           JOIN supervisor_inbox r
             ON r.event_key = substr(o.event_key, 1, length(o.event_key) - length('opened')) || 'resolved'
          WHERE o.kind='incident_opened' AND o.state='pending' AND r.state='pending'
            AND o.notify_turn_id IS NULL AND o.delivered_at IS NULL`
	coalesceMerge = `UPDATE supervisor_inbox SET state='handled', acked_by='daemon', merged_into=?, updated_at=?
                  WHERE id=? AND state='pending'`
)

func queryStringRows(ctx context.Context, q db.CoreConn, stmt string, cols int) ([][]string, error) {
	rows, err := q.QueryContext(ctx, stmt)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out [][]string
	for rows.Next() {
		row := make([]string, cols)
		ptrs := make([]any, cols)
		for i := range row {
			ptrs[i] = &row[i]
		}
		if err := rows.Scan(db.StrictDests(ptrs...)...); err != nil {
			return nil, err
		}
		out = append(out, row)
	}
	return out, rows.Err()
}

func CoalescePatrol(ctx context.Context, s *db.CoreStore) (int64, error) {
	now := db.Now()
	var merged int64
	err := s.Write(ctx, func(q db.CoreConn) error {
		health, err := queryStringRows(ctx, q, coalesceHealth, 1)
		if err != nil {
			return err
		}
		if len(health) > 0 {
			keep := health[0][0]
			for _, older := range health[1:] {
				n, err := exec(ctx, q, coalesceMerge, keep, now, older[0])
				if err != nil {
					return err
				}
				merged += n
			}
		}
		flaps, err := queryStringRows(ctx, q, coalesceFlaps, 2)
		if err != nil {
			return err
		}
		for _, f := range flaps {
			opened, resolved := f[0], f[1]
			for _, id := range []string{opened, resolved} {
				n, err := exec(ctx, q, coalesceMerge, resolved, now, id)
				if err != nil {
					return err
				}
				merged += n
			}
		}
		return nil
	})
	if err != nil {
		return 0, err
	}
	if err := CountRoleMerged(ctx, s, RolePatrol, merged); err != nil {
		return 0, err
	}
	return merged, nil
}
