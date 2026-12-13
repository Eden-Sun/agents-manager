package apierrnudge

import (
	"context"
	"database/sql"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
)

type Facts struct {
	DB     *db.CoreStore
	HoldOf func(bot string) *time.Time
}

func (f Facts) ArmFacts(ctx context.Context, bot, run string) (*ArmFacts, error) {
	var out *ArmFacts
	err := f.DB.Read(func(q db.CoreConn) error {
		b, err := db.Fetch[db.Bot](ctx, q, bot)
		if err != nil || b == nil {
			return err
		}
		r, err := db.Fetch[db.Run](ctx, q, run)
		if err != nil || r == nil {
			return err
		}
		var turn string
		var crid sql.NullString
		found, err := row(ctx, q, "SELECT id, client_request_id FROM turns WHERE run_id = ? ORDER BY created_at DESC, rowid DESC LIMIT 1", []any{run}, &turn, &crid)
		if err != nil || !found {
			return err
		}
		out = &ArmFacts{BotKind: b.Kind, BotName: b.Name, TurnError: r.TurnError, TurnID: turn}
		if crid.Valid {
			out.CRID = &crid.String
		}
		return nil
	})
	return out, err
}

func (f Facts) VerdictInput(ctx context.Context, bot string, a Armed) (VerdictInput, error) {
	var in VerdictInput
	if f.HoldOf != nil {
		in.HoldAt = f.HoldOf(bot)
	}
	err := f.DB.Read(func(q db.CoreConn) error {
		run, err := db.ActiveRun(ctx, q, bot)
		if err != nil || run == nil {
			return err
		}
		in.Run = &RunView{ID: run.ID, State: run.State, AgentStatus: run.AgentStatus, TurnError: run.TurnError}
		flying, err := db.InFlightTurn(ctx, q, run.ID)
		if err != nil {
			return err
		}
		in.InFlight = flying != nil
		var conv sql.NullString
		if _, err := row(ctx, q, "SELECT id FROM conversations WHERE bot_id = ?", []any{bot}, &conv); err != nil {
			return err
		}
		var last sql.NullString
		if _, err := row(ctx, q, VerdictSQL, []any{conv.String, run.ID}, &in.Queued, &last); err != nil {
			return err
		}
		if last.Valid {
			in.LastTurnID = &last.String
		}
		return nil
	})
	return in, err
}

func row(ctx context.Context, q db.CoreConn, query string, args []any, dest ...any) (bool, error) {
	rows, err := q.QueryContext(ctx, query, args...)
	if err != nil {
		return false, err
	}
	defer rows.Close()
	if !rows.Next() {
		return false, rows.Err()
	}
	if err := rows.Scan(db.StrictDests(dest...)...); err != nil {
		return false, err
	}
	return true, rows.Err()
}
