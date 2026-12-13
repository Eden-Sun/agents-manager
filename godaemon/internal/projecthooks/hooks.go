package projecthooks

import (
	"context"
	"errors"
	"log/slog"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/api/core"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/runners/relay"
)

const queuedSpecialistDispatchesSQL = `SELECT t.id FROM turns t JOIN conversations c ON c.id=t.conversation_id JOIN bots x ON x.id=c.bot_id
          WHERE x.project_id=? AND t.status='queued' AND t.queue_class='relay'
            AND EXISTS(SELECT 1 FROM messages m JOIN bots s ON s.id=m.relay_from WHERE m.turn_id=t.id AND m.role='user' AND s.role='specialist')
          ORDER BY t.created_at`

type Relay interface {
	Denial(ctx context.Context, turnID string) (*relay.Denial, error)
	WithdrawTurn(ctx context.Context, turnID string, den *relay.Denial) (bool, error)
}

type GitHub interface {
	DetectProject(ctx context.Context, project db.Project)
}

type Reconciler interface {
	ReconcileHost(ctx context.Context, host string) error
}

type Hooks struct {
	Store     *db.CoreStore
	Relay     Relay
	GitHub    GitHub
	Reconcile Reconciler
}

var _ core.ProjectHooks = Hooks{}

func (h Hooks) DetectGitHub(ctx context.Context, projectID string) {
	var p *db.Project
	if err := h.Store.Read(func(q db.CoreConn) error {
		var err error
		p, err = db.ProjectByID(ctx, q, projectID)
		return err
	}); err != nil || p == nil || h.GitHub == nil {
		return
	}
	h.GitHub.DetectProject(ctx, *p)
}

var ErrReconcileNotWired = errors.New("reconcile_host is not wired")

func (h Hooks) ReconcileHost(ctx context.Context, host string) error {
	if h.Reconcile == nil {
		return ErrReconcileNotWired
	}
	return h.Reconcile.ReconcileHost(ctx, host)
}

func (h Hooks) WithdrawDisabledSpecialists(ctx context.Context, projectID string) {
	if h.Relay == nil {
		slog.Warn("關閉專家派工：relay 未接線，排隊中的派工留給送達時重驗", "project_id", projectID)
		return
	}
	var turns []string
	err := h.Store.Read(func(q db.CoreConn) error {
		r, err := q.QueryContext(ctx, queuedSpecialistDispatchesSQL, projectID)
		if err != nil {
			return err
		}
		defer r.Close()
		for r.Next() {
			var id string
			if err := r.Scan(db.StrictDests(&id)...); err != nil {
				return err
			}
			turns = append(turns, id)
		}
		return r.Err()
	})
	if err != nil {
		slog.Warn("關閉專家派工：查排隊中的派工失敗；送達時仍會重驗", "error", err, "project_id", projectID)
		return
	}
	for _, turn := range turns {
		d, err := h.Relay.Denial(ctx, turn)
		if err != nil {
			slog.Warn("關閉專家派工：重驗排隊中的派工失敗；送達時仍會重驗", "error", err, "turn", turn)
			continue
		}
		if d == nil {
			continue
		}
		withdrawn, err := h.Relay.WithdrawTurn(ctx, turn, d)
		switch {
		case err != nil:
			slog.Warn("關閉專家派工：收回排隊中的派工失敗；送達時仍會重驗", "error", err, "turn", turn)
		case withdrawn:
			slog.Info("關閉專家派工：收回排隊中的派工", "turn", turn, "project_id", projectID)
		}
	}
}
