package responder

import (
	"context"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisor/health"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisor/store"
)

const (
	countOpenSQL        = "SELECT COUNT(*) FROM supervisor_inbox WHERE COALESCE(claimed_by, role)='responder' AND state!='handled'"
	countWakePendingSQL = "SELECT COUNT(*) FROM supervisor_inbox WHERE COALESCE(claimed_by, role)='responder' AND state='pending' AND COALESCE(wake, 1)=1"
)

func countOf(ctx context.Context, s *db.CoreStore, stmt string) (int64, error) {
	var n int64
	err := s.Read(func(q db.CoreConn) error {
		rows, err := q.QueryContext(ctx, stmt)
		if err != nil {
			return err
		}
		defer rows.Close()
		if rows.Next() {
			if err := rows.Scan(db.StrictDests(&n)...); err != nil {
				return err
			}
		}
		return rows.Err()
	})
	return n, err
}

func StatusJSON(ctx context.Context, d Deps) (map[string]any, error) {
	if unwired(d.Store) {
		return nil, ErrUnwired
	}
	s := d.Store
	row, err := store.GetRole(ctx, s, store.RoleResponder)
	if err != nil {
		return nil, upstream(err)
	}
	bot, err := ResponderBot(ctx, s)
	if err != nil {
		return nil, upstream(err)
	}
	var status string
	switch {
	case bot == nil && row.BotID == nil:
		status = "not_configured"
	case bot == nil:
		status = "missing"
	case row.Status != "":
		status = row.Status
	default:
		if status, err = Liveness(ctx, s, bot.ID); err != nil {
			return nil, err
		}
	}
	var unavailable any
	if r, ok := health.ReadRoleState(ctx, s, store.RoleResponder, d.Faults).UnavailableReason(); ok {
		unavailable = r
		switch r {
		case health.ReasonNeedsLogin:
			status = "needs_login"
		case health.ReasonWaitingQuota, health.ReasonNoRun:
		default:
			status = "unavailable"
		}
	}
	var run *db.Run
	if bot != nil {
		if run, err = activeRun(ctx, s, bot.ID); err != nil {
			return nil, upstream(err)
		}
	}
	runtime := map[string]any{"model": nil, "effort": nil, "started_at": nil}
	if run != nil {
		runtime["model"] = strOrNil(run.RuntimeModel)
		runtime["effort"] = strOrNil(run.RuntimeEffort)
		runtime["started_at"] = run.StartedAt
	}
	open, err := countOf(ctx, s, countOpenSQL)
	if err != nil {
		return nil, upstream(err)
	}
	wakePending, err := countOf(ctx, s, countWakePendingSQL)
	if err != nil {
		return nil, upstream(err)
	}
	var projectID any
	if bot != nil {
		projectID = bot.ProjectID
	}
	return map[string]any{
		"configured":         row.BotID != nil,
		"bot_present":        bot != nil,
		"bot_id":             strOrNil(row.BotID),
		"project_id":         projectID,
		"identity":           row.Identity,
		"model":              row.Model,
		"effort":             row.Effort,
		"runtime":            runtime,
		"status":             status,
		"unavailable_reason": unavailable,
		"status_detail":      strOrNil(row.StatusDetail),
		"quota_reset_at":     strOrNil(row.QuotaResetAt),
		"desired_running":    row.DesiredRunning != 0,
		"watchdog": map[string]any{
			"attempts":   row.WatchdogAttempts,
			"next_at":    strOrNil(row.WatchdogNextAt),
			"gave_up_at": strOrNil(row.WatchdogGaveUpAt),
		},
		"inbox_open":   open,
		"wake_pending": wakePending,
		"stats": map[string]any{
			"wakes":            row.Wakes,
			"events_delivered": row.EventsDelivered,
			"duplicates":       row.Duplicates,
			"merged":           row.Merged,
			"last_wake_at":     strOrNil(row.LastWakeAt),
			"last_wake_reason": strOrNil(row.LastWakeReason),
			"last_notify_at":   strOrNil(row.LastNotifyAt),
			"notify_next_at":   strOrNil(row.NotifyNextAt),
		},
	}, nil
}
