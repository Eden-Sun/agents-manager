package claudelive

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

func (s Store) LockBot(ctx context.Context, botID string) (func(), error) {
	g, err := s.Locks.LockBot(ctx, ports.BotID(botID))
	if err != nil {
		return nil, err
	}
	return g.Unlock, nil
}

func (s Store) FreshVisible(ctx context.Context, run db.Run) (string, bool) {
	if run.PaneID == nil {
		return "", false
	}
	p, ok := s.PaneFor(ctx, run)
	if !ok {
		return "", false
	}
	r, err := s.Herdr.PaneRead(ctx, p.Fence, p.Session, *run.PaneID, ports.PaneReadVisible, 80)
	if err != nil {
		return "", false
	}
	return r.Text, true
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

func (s Store) Bot(ctx context.Context, botID string) (*db.Bot, error) {
	return fetch[db.Bot](ctx, s.DB, botID)
}

func (s Store) Run(ctx context.Context, runID string) (*db.Run, error) {
	return fetch[db.Run](ctx, s.DB, runID)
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

func (s Store) ClearChildEffort(ctx context.Context, botID string) error {
	var model, value, fast any
	clear := int64(1)
	n, err := s.exec(ctx, `UPDATE bots SET model = COALESCE(?, model),
                effort = CASE WHEN ? = 1 THEN NULL ELSE COALESCE(?, effort) END,
                fast = COALESCE(?, fast)
          WHERE id = ? AND managed_by = 'child'
            AND (COALESCE(?, model) IS NOT model
                 OR (CASE WHEN ? = 1 THEN NULL ELSE COALESCE(?, effort) END) IS NOT effort
                 OR COALESCE(?, fast) IS NOT fast)`,
		model, clear, value, fast, botID, model, clear, value, fast)
	if err != nil {
		return err
	}
	if n > 0 {
		s.EmitBotChanged(ctx, botID)
	}
	return nil
}

func (s Store) WriteRuntime(ctx context.Context, runID string, model, effort *string) error {
	_, err := s.exec(ctx, "UPDATE runs SET runtime_model = COALESCE(?, runtime_model), runtime_effort = COALESCE(?, runtime_effort) WHERE id = ?", model, effort, runID)
	return err
}

func (s Store) WriteBot(ctx context.Context, botID string, model, effort *string) error {
	_, err := s.exec(ctx, "UPDATE bots SET model = COALESCE(?, model), effort = COALESCE(?, effort) WHERE id = ?", model, effort, botID)
	return err
}

func (s Store) EmitBotChanged(ctx context.Context, botID string) {
	s.Emit(ctx, "bot_changed", map[string]any{"bot_id": botID})
}

func (s Store) EmitBotStatus(ctx context.Context, botID string) { s.EmitStat(ctx, botID) }

type SweepDeps struct {
	KindOf func(ctx context.Context, botID string) (string, bool)
	Read   func(ctx context.Context, run db.Run) (string, bool)
}

func (b *Baselines) Sweep(ctx context.Context, d ObserveDeps, sd SweepDeps, runs []db.Run) {
	active := make([]string, 0, len(runs))
	for _, r := range runs {
		active = append(active, r.ID)
	}
	b.RetainRuns(active)
	for _, run := range runs {
		if run.State != "running" || run.PaneID == nil {
			continue
		}
		if kind, ok := sd.KindOf(ctx, run.BotID); !ok || kind != "claude" {
			continue
		}
		text, ok := sd.Read(ctx, run)
		if !ok {
			continue
		}
		b.Observe(ctx, d, run, text)
	}
}
