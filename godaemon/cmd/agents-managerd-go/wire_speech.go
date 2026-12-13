package main

import (
	"context"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
)

const speechMessageSQL = "SELECT role, content FROM messages WHERE id = ?"

func (c *core) speechMessage(ctx context.Context, id string) (role, content string, found bool, err error) {
	err = c.store.Read(func(q db.CoreConn) error {
		rows, err := q.QueryContext(ctx, speechMessageSQL, id)
		if err != nil {
			return err
		}
		defer rows.Close()
		if rows.Next() {
			if err := rows.Scan(&role, &content); err != nil {
				return err
			}
			found = true
		}
		return rows.Err()
	})
	return role, content, found, err
}
