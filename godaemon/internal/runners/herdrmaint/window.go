package herdrmaint

import (
	"context"
	"database/sql"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
)

const MaxMinutes int64 = 30

const (
	sqlRow    = "SELECT opened_at, until, opened_by, reason FROM herdr_maintenance WHERE id = 1"
	sqlSame   = "SELECT 1 FROM herdr_maintenance WHERE id = 1 AND opened_at = ?"
	sqlDelete = "DELETE FROM herdr_maintenance WHERE id = 1 AND opened_at = ?"
	sqlOpen   = "INSERT OR IGNORE INTO herdr_maintenance (id, opened_at, until, opened_by, reason) VALUES (1,?,?,?,?)"
	sqlKids   = `SELECT b.id, b.name, p.host FROM bots b JOIN projects p ON p.id = b.project_id
          WHERE b.managed_by = 'child' AND b.deleted_at IS NULL
            AND NOT EXISTS (SELECT 1 FROM runs r WHERE r.bot_id = b.id AND r.state IN ('starting','running','stopping'))
            AND EXISTS (SELECT 1 FROM runs r WHERE r.bot_id = b.id AND r.ended_at >= ?)`
)

type Window struct {
	OpenedAt string  `json:"opened_at"`
	Until    string  `json:"until"`
	OpenedBy string  `json:"opened_by"`
	Reason   *string `json:"reason"`
}

func (w Window) JSON() map[string]any {
	return map[string]any{"opened_at": w.OpenedAt, "until": w.Until, "opened_by": w.OpenedBy, "reason": optional(w.Reason)}
}

func optional(v *string) any {
	if v == nil {
		return nil
	}
	return *v
}

func Row(ctx context.Context, s *db.CoreStore) (*Window, error) {
	var out *Window
	err := s.Read(func(q db.CoreConn) error {
		rows, err := q.QueryContext(ctx, sqlRow)
		if err != nil {
			return err
		}
		defer rows.Close()
		if !rows.Next() {
			return rows.Err()
		}
		var w Window
		if err := rows.Scan(db.StrictDests(&w.OpenedAt, &w.Until, &w.OpenedBy, &w.Reason)...); err != nil {
			return err
		}
		out = &w
		return rows.Err()
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

func stillOpen(ctx context.Context, s *db.CoreStore, openedAt string) (bool, error) {
	var same bool
	err := s.Read(func(q db.CoreConn) error {
		rows, err := q.QueryContext(ctx, sqlSame, openedAt)
		if err != nil {
			return err
		}
		defer rows.Close()
		same = rows.Next()
		return rows.Err()
	})
	return same && err == nil, err
}

type kid struct{ id, name, host string }

func unreturnedChildren(ctx context.Context, s *db.CoreStore, since string) ([]kid, error) {
	var kids []kid
	err := s.Read(func(q db.CoreConn) error {
		rows, err := q.QueryContext(ctx, sqlKids, since)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var k kid
			if err := rows.Scan(db.StrictDests(&k.id, &k.name, &k.host)...); err != nil {
				return err
			}
			kids = append(kids, k)
		}
		return rows.Err()
	})
	return kids, err
}

func affected(ctx context.Context, q db.CoreConn, stmt string, args ...any) (int64, error) {
	var res sql.Result
	res, err := q.ExecContext(ctx, stmt, args...)
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}
