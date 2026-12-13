package db

import "context"

func MuseStartRunsToPrune(ctx context.Context, q CoreConn, botID, current string, keepLatest bool) ([]string, error) {
	rows, err := q.QueryContext(ctx, "SELECT id, state FROM runs WHERE bot_id = ? ORDER BY started_at DESC, id DESC", botID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	latestKept := !keepLatest
	for rows.Next() {
		var id, state string
		if err := rows.Scan(StrictDests(&id, &state)...); err != nil {
			return nil, err
		}
		if id == current || state != "stopped" && state != "exited" {
			continue
		}
		if !latestKept {
			latestKept = true
			continue
		}
		out = append(out, id)
	}
	return out, rows.Err()
}
