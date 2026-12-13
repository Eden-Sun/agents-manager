package admin

import (
	"context"
	"errors"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/share/core"
)

type Store struct {
	DB *db.CoreStore
}

var errNoStore = errors.New("share store is not wired")

func queryOne(ctx context.Context, q db.CoreConn, query string, args []any, dest ...any) (bool, error) {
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

func (s Store) read(fn func(q db.CoreConn) error) error {
	if s.DB == nil {
		return errNoStore
	}
	return s.DB.Read(fn)
}

func (s Store) ShareSiteRow(ctx context.Context, botID string, includeDeleted bool) (*SiteRow, error) {
	query := sqlSiteRowLive
	if includeDeleted {
		query = sqlSiteRowIncludingDeleted
	}
	var out *SiteRow
	err := s.read(func(q db.CoreConn) error {
		var r SiteRow
		found, err := queryOne(ctx, q, query, []any{botID}, &r.Workspace, &r.Host)
		if err != nil || !found {
			return err
		}
		out = &r
		return nil
	})
	return out, err
}

func (s Store) LiveBotProject(ctx context.Context, botID string) (string, bool, error) {
	var pid string
	found := false
	err := s.read(func(q db.CoreConn) error {
		b, err := db.Fetch[db.Bot](ctx, q, botID)
		if err != nil || b == nil || b.DeletedAt != nil {
			return err
		}
		pid, found = b.ProjectID, true
		return nil
	})
	return pid, found, err
}

func (s Store) ProjectLive(ctx context.Context, projectID string) (bool, error) {
	live := false
	err := s.read(func(q db.CoreConn) error {
		p, err := db.ProjectByID(ctx, q, projectID)
		live = err == nil && p != nil && p.DeletedAt == nil
		return err
	})
	return live, err
}

func (s Store) IsShareBot(ctx context.Context, botID string) (bool, error) {
	ok := false
	err := s.read(func(q db.CoreConn) error {
		v, err := db.IsShareBot(ctx, q, botID)
		ok = v
		return err
	})
	return ok, err
}

func (s Store) CagedWorkspace(ctx context.Context, botID string) (*string, error) {
	var ws *string
	err := s.read(func(q db.CoreConn) error {
		v, err := db.CagedWorkspace(ctx, q, botID)
		ws = v
		return err
	})
	return ws, err
}

func (s Store) ShareWorkspace(ctx context.Context, botID string) (*string, error) {
	var ws *string
	err := s.read(func(q db.CoreConn) error {
		v, err := db.ShareWorkspace(ctx, q, botID)
		ws = v
		return err
	})
	return ws, err
}

func (s Store) Share(ctx context.Context, botID string) (*core.ShareRow, error) {
	if s.DB == nil {
		return nil, errNoStore
	}
	return core.Share(ctx, s.DB, botID)
}

func (s Store) InsertShareBot(ctx context.Context, botID, profile, workspace string) error {
	if s.DB == nil {
		return errNoStore
	}
	return core.InsertShareBot(ctx, s.DB, botID, profile, workspace)
}

func (s Store) DeleteRestricted(ctx context.Context, botID string) error {
	if s.DB == nil {
		return errNoStore
	}
	return core.DeleteRestricted(ctx, s.DB, botID)
}

func (s Store) SetBotCwd(ctx context.Context, botID, workspace string) error {
	if s.DB == nil {
		return errNoStore
	}
	return s.DB.Write(ctx, func(q db.CoreConn) error {
		_, err := q.ExecContext(ctx, sqlSetBotCwd, workspace, botID)
		return err
	})
}

func (s Store) ShareOutboxes(ctx context.Context) ([][2]string, error) {
	out := [][2]string{}
	err := s.read(func(q db.CoreConn) error {
		rows, err := q.QueryContext(ctx, sqlShareOutboxes)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var id, host string
			if err := rows.Scan(db.StrictDests(&id, &host)...); err != nil {
				return err
			}
			out = append(out, [2]string{id, host})
		}
		return rows.Err()
	})
	return out, err
}

func (s Store) ProjectHasLiveShareBot(ctx context.Context, projectID string) (*string, error) {
	var hit *string
	err := s.read(func(q db.CoreConn) error {
		var id string
		found, err := queryOne(ctx, q, sqlProjectHasLiveShareBot, []any{projectID}, &id)
		if err != nil || !found {
			return err
		}
		hit = &id
		return nil
	})
	return hit, err
}

func (s Store) ProjectRestrictedBots(ctx context.Context, projectID string) ([]string, error) {
	out := []string{}
	err := s.read(func(q db.CoreConn) error {
		rows, err := q.QueryContext(ctx, sqlProjectRestrictedBots, projectID)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var id string
			if err := rows.Scan(db.StrictDests(&id)...); err != nil {
				return err
			}
			out = append(out, id)
		}
		return rows.Err()
	})
	return out, err
}

func (s Store) QueueKeep(ctx context.Context, host, botID string) error {
	if s.DB == nil {
		return errNoStore
	}
	return core.QueueKeep(ctx, s.DB, host, botID)
}

func (s Store) ForgetKeep(ctx context.Context, host, botID string) error {
	if s.DB == nil {
		return errNoStore
	}
	return core.ForgetKeep(ctx, s.DB, host, botID)
}

func (s Store) PendingKeeps(ctx context.Context) ([]core.KeepPending, error) {
	if s.DB == nil {
		return nil, errNoStore
	}
	return core.PendingKeeps(ctx, s.DB)
}

func (s Store) SettleKeep(ctx context.Context, host, botID string, seq int64) error {
	if s.DB == nil {
		return errNoStore
	}
	return core.SettleKeep(ctx, s.DB, host, botID, seq)
}

func (s Store) NoteKeepFailure(ctx context.Context, host, botID string, seq int64, errText string) error {
	if s.DB == nil {
		return errNoStore
	}
	return core.NoteKeepFailure(ctx, s.DB, host, botID, seq, errText)
}

func (s Store) HostOfBot(ctx context.Context, botID string) (*string, error) {
	if s.DB == nil {
		return nil, errNoStore
	}
	return core.HostOfBot(ctx, s.DB, botID)
}

func (s Store) IsActiveShare(ctx context.Context, botID string) (bool, error) {
	if s.DB == nil {
		return false, errNoStore
	}
	return core.IsActiveShare(ctx, s.DB, botID)
}

func (s Store) RevokeBot(ctx context.Context, botID string) error {
	if s.DB == nil {
		return errNoStore
	}
	return core.RevokeBot(ctx, s.DB, botID)
}

func (s Store) ProjectShareIDs(ctx context.Context, projectID string) ([]string, error) {
	if s.DB == nil {
		return nil, errNoStore
	}
	return core.ProjectShareIDs(ctx, s.DB, projectID)
}

func (s Store) RevokeProject(ctx context.Context, projectID string) error {
	if s.DB == nil {
		return errNoStore
	}
	return core.RevokeProject(ctx, s.DB, projectID)
}
