package events

import (
	"context"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
)

const (
	sqlSetAgentStatus        = "UPDATE runs SET agent_status = ? WHERE id = ?"
	sqlClearWorkspaceBinding = "UPDATE projects SET workspace_id = NULL WHERE workspace_id = ? AND host = ? AND handed_off_to IS NULL"
	sqlLiveBotsOnHost        = "SELECT b.id FROM bots b JOIN projects p ON p.id = b.project_id WHERE b.deleted_at IS NULL AND p.deleted_at IS NULL AND p.host = ? ORDER BY b.created_at"
	managedByChild           = "child"
)

type Store struct {
	S *db.CoreStore
}

var (
	_ StatusStore = Store{}
	_ CloseStore  = Store{}
)

func (s Store) ActiveRunsForPane(ctx context.Context, host, pane, session, fallback string) (runs []db.Run, err error) {
	err = s.S.Read(func(q db.CoreConn) error {
		runs, err = db.ActiveRunsForPane(ctx, q, host, pane, session, fallback)
		return err
	})
	return runs, err
}

func (s Store) BotHandedOffTo(ctx context.Context, bot string) (to *string, err error) {
	err = s.S.Read(func(q db.CoreConn) error {
		to, err = db.BotHandedOffTo(ctx, q, bot)
		return err
	})
	return to, err
}

func (s Store) SetAgentStatus(ctx context.Context, runID, status string) error {
	return s.S.Write(ctx, func(q db.CoreConn) error {
		_, err := q.ExecContext(ctx, sqlSetAgentStatus, status, runID)
		return err
	})
}

func (s Store) InFlightTurn(ctx context.Context, runID string) (found bool, err error) {
	err = s.S.Read(func(q db.CoreConn) error {
		turn, err := db.InFlightTurn(ctx, q, runID)
		found = turn != nil
		return err
	})
	return found, err
}

func (s Store) RunByID(ctx context.Context, runID string) (run *db.Run, err error) {
	err = s.S.Read(func(q db.CoreConn) error {
		run, err = db.Fetch[db.Run](ctx, q, runID)
		return err
	})
	return run, err
}

func (s Store) bot(ctx context.Context, id string) (bot *db.Bot, err error) {
	err = s.S.Read(func(q db.CoreConn) error {
		bot, err = db.Fetch[db.Bot](ctx, q, id)
		return err
	})
	return bot, err
}

func (s Store) BotKind(ctx context.Context, bot string) (string, error) {
	b, err := s.bot(ctx, bot)
	if err != nil || b == nil {
		return "", err
	}
	return b.Kind, nil
}

func (s Store) BotIsChild(ctx context.Context, botID string) (bool, error) {
	b, err := s.bot(ctx, botID)
	if err != nil || b == nil {
		return false, err
	}
	return b.ManagedBy == managedByChild, nil
}

func (s Store) LiveBotsOnHost(ctx context.Context, host string) (ids []string, err error) {
	err = s.S.Read(func(q db.CoreConn) error {
		rows, err := q.QueryContext(ctx, sqlLiveBotsOnHost, host)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var id string
			if err := rows.Scan(db.StrictDests(&id)...); err != nil {
				return err
			}
			ids = append(ids, id)
		}
		return rows.Err()
	})
	return ids, err
}

func (s Store) ActiveRun(ctx context.Context, botID string) (run *db.Run, err error) {
	err = s.S.Read(func(q db.CoreConn) error {
		run, err = db.ActiveRun(ctx, q, botID)
		return err
	})
	return run, err
}

func (s Store) ClearWorkspaceBinding(ctx context.Context, host, workspaceID string) error {
	return s.S.Write(ctx, func(q db.CoreConn) error {
		_, err := q.ExecContext(ctx, sqlClearWorkspaceBinding, workspaceID, host)
		return err
	})
}
