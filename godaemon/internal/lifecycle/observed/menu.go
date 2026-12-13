package observed

import (
	"context"
	"database/sql"
	"strings"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/tuiprompts"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

func menuKey(run ports.RunID) string { return "menu:" + run }

func falseKey(run ports.RunID) string { return "fblocked:" + run }

func (t *Tracker) MenuOwned(run ports.RunID) bool {
	_, ok := t.receipt(menuKey(run))
	return ok
}

func (t *Tracker) FalseBlockedOwned(run ports.RunID) bool {
	_, ok := t.receipt(falseKey(run))
	return ok
}

func (t *Tracker) resetMenuClearCount(key string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	o, ok := t.owned[key]
	if !ok {
		return
	}
	if i := strings.LastIndex(o.turn, ":"); i >= 0 {
		o.turn = o.turn[:i] + ":0"
		t.owned[key] = o
	}
}

func otherMenuOwner(screen string) bool {
	if _, ok := tuiprompts.ColdResumeChoice(screen); ok {
		return true
	}
	if _, ok := tuiprompts.DangerousRmPrompt(screen); ok {
		return true
	}
	return tuiprompts.IsAutoModeOffer(screen) || tuiprompts.IsSessionPausedMenu(screen) ||
		tuiprompts.IsSwitchModelDialog(screen) || tuiprompts.IsFeedbackSurvey(screen) ||
		tuiprompts.IsLoginMenu(screen)
}

type latestTurn struct {
	id        string
	status    string
	completed *string
	delivery  string
}

func (t *Tracker) latestTurnOf(ctx context.Context, run string) (*latestTurn, error) {
	var out *latestTurn
	err := t.d.Store.Read(func(q db.CoreConn) error {
		rows, err := q.QueryContext(ctx, "SELECT id,status,completed_at,delivery FROM turns WHERE run_id=? ORDER BY created_at DESC,id DESC LIMIT 1", run)
		if err != nil {
			return err
		}
		defer rows.Close()
		if !rows.Next() {
			return rows.Err()
		}
		var lt latestTurn
		var completed sql.NullString
		if err := rows.Scan(db.StrictDests(&lt.id, &lt.status, &completed, &lt.delivery)...); err != nil {
			return err
		}
		if completed.Valid {
			lt.completed = &completed.String
		}
		out = &lt
		return rows.Err()
	})
	return out, err
}

func (t *Tracker) eligibleMenuTurn(ctx context.Context, run db.Run) (*string, error) {
	latest, err := t.latestTurnOf(ctx, run.ID)
	if err != nil || latest == nil {
		return nil, err
	}
	inFlight, err := t.inFlight(ctx, run.ID)
	if err != nil {
		return nil, err
	}
	if latest.status == "in_flight" {
		if inFlight != nil && inFlight.ID == latest.id && latest.delivery == "ok" {
			return &latest.id, nil
		}
		return nil, nil
	}
	if inFlight != nil {
		return nil, nil
	}
	switch latest.status {
	case "completed", "completed_fallback", "failed":
	default:
		return nil, nil
	}
	if latest.status == "completed_fallback" || (latest.completed != nil && *latest.completed >= db.IsoIn(-1800)) {
		return &latest.id, nil
	}
	return nil, nil
}
