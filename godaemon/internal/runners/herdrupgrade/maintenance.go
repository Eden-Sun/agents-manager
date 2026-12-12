package herdrupgrade

import (
	"context"
	"database/sql"
	"errors"
	"log/slog"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/goneburst"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/runners/reconcile"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisorinbox"
)

const (
	MaxMinutes = 30

	KindMaintenanceStart   = "herdr_maintenance_start"
	KindMaintenanceEnd     = "herdr_maintenance_end"
	KindMaintenanceExpired = "herdr_maintenance_expired"

	retireWhy      = "herdr_maintenance_closed"
	expiryTaskName = "herdr maintenance expiry"

	sqlWindowRow    = "SELECT opened_at, until, opened_by, reason FROM herdr_maintenance WHERE id = 1"
	sqlWindowSame   = "SELECT 1 FROM herdr_maintenance WHERE id = 1 AND opened_at = ?"
	sqlWindowDelete = "DELETE FROM herdr_maintenance WHERE id = 1 AND opened_at = ?"
	sqlWindowInsert = "INSERT OR IGNORE INTO herdr_maintenance (id, opened_at, until, opened_by, reason) VALUES (1,?,?,?,?)"
	sqlUnreturned   = `SELECT b.id, b.name, p.host FROM bots b JOIN projects p ON p.id = b.project_id
          WHERE b.managed_by = 'child' AND b.deleted_at IS NULL
            AND NOT EXISTS (SELECT 1 FROM runs r WHERE r.bot_id = b.id AND r.state IN ('starting','running','stopping'))
            AND EXISTS (SELECT 1 FROM runs r WHERE r.bot_id = b.id AND r.ended_at >= ?)`
)

var errWindowRollback = errors.New("herdr maintenance write rolled back")

type Window struct {
	OpenedAt string  `json:"opened_at"`
	Until    string  `json:"until"`
	OpenedBy string  `json:"opened_by"`
	Reason   *string `json:"reason"`
}

type Retirer interface {
	RetirementBlock(ctx context.Context, botID string) (*string, error)
	Retire(ctx context.Context, botID, why string, mode reconcile.RetireMode) (reconcile.RetireOutcome, error)
}

type DeferredPasses interface {
	ScheduleDeferredPass(host string)
}

type Windows struct {
	Store    *db.CoreStore
	Retire   Retirer
	Deferred DeferredPasses
	Tasks    ports.BgTasks
	Clock    ports.Clock
}

func (w *Windows) ready() bool {
	return w != nil && w.Store != nil && w.Retire != nil && w.Deferred != nil && w.Tasks != nil && w.Clock != nil
}

func (w *Windows) Row(ctx context.Context) (*Window, error) {
	var out *Window
	err := w.Store.Read(func(q db.CoreConn) error {
		rows, err := q.QueryContext(ctx, sqlWindowRow)
		if err != nil {
			return err
		}
		defer func() { _ = rows.Close() }()
		if !rows.Next() {
			return rows.Err()
		}
		var got Window
		var reason sql.NullString
		if err := rows.Scan(&got.OpenedAt, &got.Until, &got.OpenedBy, &reason); err != nil {
			return err
		}
		if reason.Valid {
			got.Reason = &reason.String
		}
		out = &got
		return rows.Err()
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

func (w *Windows) Active(ctx context.Context) (*Window, error) {
	cur, err := w.Row(ctx)
	if err != nil || cur == nil {
		return nil, err
	}
	if goneburst.CmpTS(cur.Until, db.Now()) > 0 {
		return cur, nil
	}
	reason := "截止時間到了，自動結束"
	if _, _, err := w.Close(ctx, *cur, KindMaintenanceExpired, "system", &reason); err != nil {
		return nil, err
	}
	return nil, nil
}

func (w *Windows) HerdrMaintenanceActive(ctx context.Context) (bool, error) {
	cur, err := w.Active(ctx)
	return cur != nil, err
}

func (w *Windows) Close(ctx context.Context, win Window, kind, actor string, reason *string) (closed bool, retired []string, err error) {
	same, err := w.sameWindow(ctx, win.OpenedAt)
	if err != nil {
		return false, nil, err
	}
	if !same {
		return false, []string{}, nil
	}
	retired, err = w.retireUnreturnedChildren(ctx, win.OpenedAt)
	if err != nil {
		return false, nil, err
	}
	err = w.Store.Write(ctx, func(q db.CoreConn) error {
		res, err := q.ExecContext(ctx, sqlWindowDelete, win.OpenedAt)
		if err != nil {
			return err
		}
		gone, err := res.RowsAffected()
		if err != nil {
			return err
		}
		if gone == 0 {
			return errWindowRollback
		}
		_, err = supervisorinbox.AddNoteTx(ctx, q, kind, map[string]any{
			"opened_at": win.OpenedAt, "until": win.Until, "opened_by": win.OpenedBy, "closed_by": actor,
			"reason": optional(reason), "retired_children": retired,
		})
		return err
	})
	if errors.Is(err, errWindowRollback) {
		return false, retired, nil
	}
	if err != nil {
		return false, nil, err
	}
	slog.Info("herdr maintenance closed", "kind", kind, "actor", actor, "retired", len(retired))
	return true, retired, nil
}

func (w *Windows) sameWindow(ctx context.Context, openedAt string) (bool, error) {
	same := false
	err := w.Store.Read(func(q db.CoreConn) error {
		rows, err := q.QueryContext(ctx, sqlWindowSame, openedAt)
		if err != nil {
			return err
		}
		defer func() { _ = rows.Close() }()
		same = rows.Next()
		return rows.Err()
	})
	return same, err
}

type unreturned struct {
	id, name, host string
}

func (w *Windows) unreturnedChildren(ctx context.Context, since string) ([]unreturned, error) {
	var kids []unreturned
	err := w.Store.Read(func(q db.CoreConn) error {
		rows, err := q.QueryContext(ctx, sqlUnreturned, since)
		if err != nil {
			return err
		}
		defer func() { _ = rows.Close() }()
		for rows.Next() {
			var k unreturned
			if err := rows.Scan(&k.id, &k.name, &k.host); err != nil {
				return err
			}
			kids = append(kids, k)
		}
		return rows.Err()
	})
	return kids, err
}

func (w *Windows) retireUnreturnedChildren(ctx context.Context, since string) ([]string, error) {
	kids, err := w.unreturnedChildren(ctx, since)
	if err != nil {
		return nil, err
	}
	names := []string{}
	var firstErr error
	for _, k := range kids {
		reason, err := w.Retire.RetirementBlock(ctx, k.id)
		if err != nil {
			slog.Warn("herdr maintenance: cannot read child retirement guard; child kept and reconciliation deferred", "host", k.host, "bot", k.name, "error", err)
			w.Deferred.ScheduleDeferredPass(k.host)
			continue
		}
		if reason != nil {
			slog.Info("herdr maintenance: child kept by a persisted retirement guard", "host", k.host, "bot", k.name, "reason", *reason)
			continue
		}
		outcome, err := w.Retire.Retire(ctx, k.id, retireWhy, reconcile.RetireImplicit)
		if err != nil {
			slog.Warn("herdr maintenance: could not retire a child; the window stays open for a retry", "host", k.host, "bot", k.name, "error", err)
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		if outcome == reconcile.RetireRetired {
			slog.Info("herdr maintenance over: child never came back, retired", "bot", k.name)
			names = append(names, k.name)
		}
	}
	if firstErr != nil {
		return nil, firstErr
	}
	return names, nil
}

func (w *Windows) ArmExpiry(ctx context.Context, until string) {
	at, err := time.Parse(time.RFC3339Nano, until)
	if err != nil {
		return
	}
	wait := max(at.Sub(w.Clock.Now()), 0) + time.Second
	w.Tasks.Go(context.WithoutCancel(ctx), expiryTaskName, func(ctx context.Context) {
		if w.Clock.Sleep(ctx, wait) != nil {
			return
		}
		for attempt := 0; ; attempt++ {
			_, err := w.Active(ctx)
			if err == nil {
				return
			}
			slog.Warn("herdr maintenance expiry check failed; retrying", "attempt", attempt, "error", err)
			if w.Clock.Sleep(ctx, reconcile.RecoveryRetryDelay(attempt)) != nil {
				return
			}
		}
	})
}

func (w *Windows) OpenAs(ctx context.Context, minutes int64, actor, reason string) (*Window, error) {
	openedAt := db.Now()
	until := db.IsoIn(minutes * 60)
	err := w.Store.Write(ctx, func(q db.CoreConn) error {
		res, err := q.ExecContext(ctx, sqlWindowInsert, openedAt, until, actor, reason)
		if err != nil {
			return err
		}
		inserted, err := res.RowsAffected()
		if err != nil {
			return err
		}
		if inserted == 0 {
			return errWindowRollback
		}
		_, err = supervisorinbox.AddNoteTx(ctx, q, KindMaintenanceStart, map[string]any{
			"opened_at": openedAt, "until": until, "opened_by": actor, "reason": reason,
		})
		return err
	})
	if errors.Is(err, errWindowRollback) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	w.ArmExpiry(ctx, until)
	slog.Info("herdr maintenance opened", "actor", actor, "until", until, "reason", reason)
	return w.Row(ctx)
}

func (w *Windows) CloseAs(ctx context.Context, win Window, actor string, reason *string) ([]string, error) {
	_, retired, err := w.Close(ctx, win, KindMaintenanceEnd, actor, reason)
	return retired, err
}

func optional(s *string) any {
	if s == nil {
		return nil
	}
	return *s
}
