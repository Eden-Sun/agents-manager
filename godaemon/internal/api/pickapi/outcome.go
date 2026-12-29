package pickapi

import (
	"context"
	"database/sql"
	"math"
	"strings"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/relay/pickrules"
)

const (
	outcomeWindow  = 120 * time.Second
	outcomeLayout  = "2006-01-02T15:04:05.000Z"
	sqlRequestSpan = "SELECT r.id, r.to_bot_id, r.state, r.created_at, t.status, t.delivery, t.delivered_at " +
		"FROM relay_requests r LEFT JOIN turns t ON t.id = r.to_turn_id " +
		"WHERE r.from_bot_id = ? AND r.cluster = ? AND r.created_at >= ? AND r.created_at <= ? " +
		"ORDER BY r.created_at, r.id"
)

type Outcome struct {
	RequestID    string   `json:"request_id"`
	FinalBotID   string   `json:"final_bot_id"`
	StartDelay   *float64 `json:"start_delay_secs,omitempty"`
	RequestState string   `json:"request_state"`
	TurnStatus   *string  `json:"turn_status,omitempty"`
	TurnDelivery *string  `json:"turn_delivery,omitempty"`
}

type shadowRow struct {
	pickrules.Row
	*Outcome
}

func joinOutcomes(ctx context.Context, store *db.CoreStore, rows []pickrules.Row) ([]*Outcome, error) {
	out := make([]*Outcome, len(rows))
	if store == nil {
		return out, nil
	}
	used := map[string]bool{}
	err := store.ReadSnapshot(ctx, func(q db.CoreConn) error {
		for i, r := range rows {
			if r.FromBot == "" || !strings.HasPrefix(r.Target, "bot:auto:") {
				continue
			}
			at, err := time.Parse(time.RFC3339, r.At)
			if err != nil {
				continue
			}
			out[i], err = firstOutcome(ctx, q, r.FromBot, strings.TrimPrefix(r.Target, "bot:"), at, used)
			if err != nil {
				return err
			}
		}
		return nil
	})
	return out, err
}

func firstOutcome(ctx context.Context, q db.CoreConn, from, cluster string, at time.Time, used map[string]bool) (*Outcome, error) {
	rs, err := q.QueryContext(ctx, sqlRequestSpan, from, cluster, at.UTC().Format(outcomeLayout), at.Add(outcomeWindow).UTC().Format(outcomeLayout))
	if err != nil {
		return nil, err
	}
	defer rs.Close()
	for rs.Next() {
		var id, toBot, state, created string
		var turnStatus, turnDelivery, delivered sql.NullString
		if err := rs.Scan(db.StrictDests(&id, &toBot, &state, &created, &turnStatus, &turnDelivery, &delivered)...); err != nil {
			return nil, err
		}
		if used[id] {
			continue
		}
		used[id] = true
		o := &Outcome{RequestID: id, FinalBotID: toBot, RequestState: state}
		if turnStatus.Valid {
			o.TurnStatus = &turnStatus.String
		}
		if turnDelivery.Valid {
			o.TurnDelivery = &turnDelivery.String
		}
		if turnDelivery.String == "ok" && delivered.Valid {
			if secs, ok := startDelay(created, delivered.String); ok {
				o.StartDelay = &secs
			}
		}
		return o, rs.Err()
	}
	return nil, rs.Err()
}

func startDelay(created, delivered string) (float64, bool) {
	c, err := time.Parse(time.RFC3339Nano, created)
	if err != nil {
		return 0, false
	}
	d, err := time.Parse(time.RFC3339Nano, delivered)
	if err != nil || d.Before(c) {
		return 0, false
	}
	return math.Round(d.Sub(c).Seconds()*10) / 10, true
}
