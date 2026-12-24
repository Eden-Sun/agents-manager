package db

import "context"

const agmBotSQL = "SELECT b.id, b.name FROM (SELECT 0 AS o, bot_id FROM supervisor_roles WHERE role='responder' UNION ALL SELECT 1 AS o, bot_id FROM supervisors WHERE id='AGM') a JOIN bots b ON b.id=a.bot_id WHERE b.deleted_at IS NULL ORDER BY a.o LIMIT 1"

func AgmBot(ctx context.Context, q CoreConn) (id, name string, found bool, err error) {
	rows, err := q.QueryContext(ctx, agmBotSQL)
	if err != nil {
		return "", "", false, err
	}
	defer rows.Close()
	if rows.Next() {
		if err := rows.Scan(StrictDests(&id, &name)...); err != nil {
			return "", "", false, err
		}
		found = true
	}
	return id, name, found, rows.Err()
}
