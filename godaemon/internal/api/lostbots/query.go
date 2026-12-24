package lostbots

import (
	"context"
	"sort"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
)

const (
	lostReason   = "agent not found during reconcile"
	lookbackSecs = int64(24 * 60 * 60)
	waveWindow   = 60 * time.Second
	waveMin      = 3
)

const sqlLost = `SELECT p.host, b.id, b.name, b.project_id, p.label, b.kind,
       CASE WHEN p.deputy_bot_id = b.id AND COALESCE(b.role, '') != 'manager' THEN 'deputy' ELSE b.role END,
       r.id, r.ended_at
  FROM runs r JOIN bots b ON b.id = r.bot_id JOIN projects p ON p.id = b.project_id
 WHERE r.state = 'exited' AND r.exit_reason = ? AND r.ended_at >= ?
   AND b.deleted_at IS NULL AND b.managed_by != 'child' AND b.parent_bot_id IS NULL
   AND p.deleted_at IS NULL AND p.handed_off_to IS NULL
   AND r.id = (SELECT id FROM runs WHERE bot_id = b.id ORDER BY started_at DESC, rowid DESC LIMIT 1)
   AND NOT EXISTS (SELECT 1 FROM runs a WHERE a.bot_id = b.id AND a.state IN ('starting','running','stopping'))
 ORDER BY r.ended_at DESC, b.position, b.id`

type Bot struct {
	BotID        string  `json:"bot_id"`
	Name         string  `json:"name"`
	ProjectID    string  `json:"project_id"`
	ProjectLabel string  `json:"project_label"`
	Kind         string  `json:"kind"`
	Role         *string `json:"role"`
	RunID        string  `json:"run_id"`
	EndedAt      string  `json:"ended_at"`
}

type Host struct {
	Host      string `json:"host"`
	Connected bool   `json:"connected"`
	LostAt    string `json:"lost_at"`
	Bots      []Bot  `json:"bots"`
}

func query(ctx context.Context, q db.CoreConn, cutoff string) ([]Host, error) {
	rows, err := q.QueryContext(ctx, sqlLost, lostReason, cutoff)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	byHost := map[string][]Bot{}
	for rows.Next() {
		var host string
		var b Bot
		if err := rows.Scan(db.StrictDests(&host, &b.BotID, &b.Name, &b.ProjectID, &b.ProjectLabel, &b.Kind, &b.Role, &b.RunID, &b.EndedAt)...); err != nil {
			return nil, err
		}
		byHost[host] = append(byHost[host], b)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	out := []Host{}
	for host, bots := range byHost {
		wave, err := newestWave(bots)
		if err != nil {
			return nil, err
		}
		if wave != nil {
			out = append(out, Host{Host: host, LostAt: wave[len(wave)-1].EndedAt, Bots: wave})
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Host < out[j].Host })
	return out, nil
}

func newestWave(bots []Bot) ([]Bot, error) {
	at := make([]time.Time, len(bots))
	for i, b := range bots {
		t, err := time.Parse(time.RFC3339Nano, b.EndedAt)
		if err != nil {
			return nil, err
		}
		at[i] = t
	}
	for i := range bots {
		j := i + 1
		for j < len(bots) && at[i].Sub(at[j]) <= waveWindow {
			j++
		}
		if j-i >= waveMin {
			return bots[i:j], nil
		}
	}
	return nil, nil
}
