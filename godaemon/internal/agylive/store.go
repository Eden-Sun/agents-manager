package agylive

import (
	"context"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

type Pane struct {
	Fence   ports.HostFence
	Session ports.SessionID
}

type Store struct {
	DB       *db.CoreStore
	Locks    ports.BotLock
	Herdr    ports.HerdrPort
	PaneFor  func(ctx context.Context, run db.Run) (Pane, bool)
	Emit     func(ctx context.Context, kind string, payload map[string]any)
	EmitStat func(ctx context.Context, botID string)
}

func fetch[T db.Record](ctx context.Context, s *db.CoreStore, id string) (*T, error) {
	var out *T
	err := s.Read(func(q db.CoreConn) error {
		var err error
		out, err = db.Fetch[T](ctx, q, id)
		return err
	})
	return out, err
}

func (s Store) Run(ctx context.Context, id string) (*db.Run, error) {
	return fetch[db.Run](ctx, s.DB, id)
}
func (s Store) Bot(ctx context.Context, id string) (*db.Bot, error) {
	return fetch[db.Bot](ctx, s.DB, id)
}

func (s Store) exec(ctx context.Context, q string, args ...any) (int64, error) {
	var n int64
	err := s.DB.Write(ctx, func(c db.CoreConn) error {
		r, err := c.ExecContext(ctx, q, args...)
		if err != nil {
			return err
		}
		n, err = r.RowsAffected()
		return err
	})
	return n, err
}

func (s Store) FollowChildModel(ctx context.Context, botID, model string) error {
	var effort, fast any
	clear := int64(0)
	n, err := s.exec(ctx, `UPDATE bots SET model = COALESCE(?, model),
                effort = CASE WHEN ? = 1 THEN NULL ELSE COALESCE(?, effort) END,
                fast = COALESCE(?, fast)
          WHERE id = ? AND managed_by = 'child'
            AND (COALESCE(?, model) IS NOT model
                 OR (CASE WHEN ? = 1 THEN NULL ELSE COALESCE(?, effort) END) IS NOT effort
                 OR COALESCE(?, fast) IS NOT fast)`,
		model, clear, effort, fast, botID, model, clear, effort, fast)
	if err != nil {
		return err
	}
	if n > 0 {
		s.Emit(ctx, "bot_changed", map[string]any{"bot_id": botID})
	}
	return nil
}

func (s Store) WriteRuntimeModel(ctx context.Context, runID, model string) error {
	_, err := s.exec(ctx, "UPDATE runs SET runtime_model = ? WHERE id = ?", model, runID)
	return err
}

func (s Store) WriteStatusJSON(ctx context.Context, runID, statusJSON string) error {
	_, err := s.exec(ctx, "UPDATE runs SET status_json = ? WHERE id = ?", statusJSON, runID)
	return err
}

func (s Store) EmitBotStatus(ctx context.Context, botID string) { s.EmitStat(ctx, botID) }

func (s Store) LockBot(ctx context.Context, botID string) (func(), error) {
	g, err := s.Locks.LockBot(ctx, ports.BotID(botID))
	if err != nil {
		return nil, err
	}
	return g.Unlock, nil
}

func (s Store) ActiveRunID(ctx context.Context, botID string) (string, bool) {
	var r *db.Run
	if err := s.DB.Read(func(q db.CoreConn) error {
		var err error
		r, err = db.ActiveRun(ctx, q, botID)
		return err
	}); err != nil || r == nil {
		return "", false
	}
	return r.ID, true
}

func (s Store) Read(ctx context.Context, runID, paneID, source string, lines uint32) (string, bool) {
	run, err := s.Run(ctx, runID)
	if err != nil || run == nil || run.PaneID == nil || *run.PaneID != paneID {
		return "", false
	}
	p, ok := s.PaneFor(ctx, *run)
	if !ok {
		return "", false
	}
	r, err := s.Herdr.PaneRead(ctx, p.Fence, p.Session, paneID, ports.PaneReadSource(source), lines)
	if err != nil {
		return "", false
	}
	return r.Text, true
}
