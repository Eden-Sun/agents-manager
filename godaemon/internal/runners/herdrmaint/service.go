package herdrmaint

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/rstime"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/runners/reconcile"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisor/store"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisorinbox"
)

const (
	TaskName = "herdr-maintenance"

	KindStart   = "herdr_maintenance_start"
	KindEnd     = "herdr_maintenance_end"
	KindExpired = "herdr_maintenance_expired"

	retireWhy     = "herdr_maintenance_closed"
	expiredReason = "截止時間到了，自動結束"
)

var (
	ErrNotWired        = errors.New("herdr maintenance: dependency not wired")
	ErrGuardNotWired   = fmt.Errorf("%w: child retirement guard", ErrNotWired)
	ErrRetirerNotWired = fmt.Errorf("%w: child retirement", ErrNotWired)

	errRollback = errors.New("herdr maintenance: nothing to commit")
)

type Guard interface {
	RetirementBlock(ctx context.Context, botID string) (*string, error)
}

type Retirer interface {
	Retire(ctx context.Context, botID, why string, mode reconcile.RetireMode) (reconcile.RetireOutcome, error)
}

type Deferrer interface {
	ScheduleDeferredPass(host string)
}

type Spawner interface {
	Go(ctx context.Context, name string, fn func(context.Context))
}

type Deps struct {
	Store    *db.CoreStore
	Clock    ports.Clock
	Spawner  Spawner
	Lifetime context.Context
	Guard    func() Guard
	Retirer  func() Retirer
	Deferred func() Deferrer
}

type Service struct{ deps Deps }

func New(deps Deps) (*Service, error) {
	if deps.Store == nil || deps.Clock == nil || deps.Spawner == nil || deps.Lifetime == nil ||
		deps.Guard == nil || deps.Retirer == nil || deps.Deferred == nil {
		return nil, ErrNotWired
	}
	return &Service{deps: deps}, nil
}

func (s *Service) Missing() []string {
	var out []string
	if s.deps.Guard() == nil {
		out = append(out, "child retirement guard")
	}
	if s.deps.Retirer() == nil {
		out = append(out, "child retirement")
	}
	if s.deps.Deferred() == nil {
		out = append(out, "deferred reconcile pass")
	}
	return out
}

func (s *Service) Row(ctx context.Context) (*Window, error) { return Row(ctx, s.deps.Store) }

func (s *Service) Active(ctx context.Context) (*Window, error) {
	w, err := Row(ctx, s.deps.Store)
	if err != nil || w == nil {
		return nil, err
	}
	if store.CmpTS(w.Until, db.Now()) > 0 {
		return w, nil
	}
	reason := expiredReason
	if _, err := s.close(ctx, *w, KindExpired, "system", &reason); err != nil {
		return nil, err
	}
	return nil, nil
}

func (s *Service) HerdrMaintenanceActive(ctx context.Context) (bool, error) {
	w, err := s.Active(ctx)
	return w != nil, err
}

type CloseOutcome struct {
	Closed  bool
	Retired []string
}

func (s *Service) close(ctx context.Context, w Window, kind, actor string, reason *string) (CloseOutcome, error) {
	same, err := stillOpen(ctx, s.deps.Store, w.OpenedAt)
	if err != nil {
		return CloseOutcome{}, err
	}
	if !same {
		return CloseOutcome{Retired: []string{}}, nil
	}
	retired, err := s.retireUnreturnedChildren(ctx, w.OpenedAt)
	if err != nil {
		return CloseOutcome{}, err
	}
	err = s.deps.Store.Write(ctx, func(q db.CoreConn) error {
		gone, err := affected(ctx, q, sqlDelete, w.OpenedAt)
		if err != nil {
			return err
		}
		if gone == 0 {
			return errRollback
		}
		_, err = supervisorinbox.AddNoteTx(ctx, q, kind, map[string]any{
			"opened_at": w.OpenedAt, "until": w.Until, "opened_by": w.OpenedBy, "closed_by": actor,
			"reason": optional(reason), "retired_children": retired,
		})
		return err
	})
	if errors.Is(err, errRollback) {
		return CloseOutcome{Retired: retired}, nil
	}
	if err != nil {
		return CloseOutcome{}, err
	}
	slog.Info("herdr maintenance closed", "kind", kind, "actor", actor, "retired", len(retired))
	return CloseOutcome{Closed: true, Retired: retired}, nil
}

func (s *Service) retirementBlock(ctx context.Context, botID string) (*string, error) {
	guard := s.deps.Guard()
	if guard == nil {
		return nil, ErrGuardNotWired
	}
	return guard.RetirementBlock(ctx, botID)
}

func (s *Service) retire(ctx context.Context, botID string) (reconcile.RetireOutcome, error) {
	retirer := s.deps.Retirer()
	if retirer == nil {
		return "", ErrRetirerNotWired
	}
	return retirer.Retire(ctx, botID, retireWhy, reconcile.RetireImplicit)
}

func (s *Service) deferPass(host string) {
	d := s.deps.Deferred()
	if d == nil {
		slog.Warn("herdr maintenance: the deferred reconcile pass is not wired; nothing was scheduled", "host", host)
		return
	}
	d.ScheduleDeferredPass(host)
}

func (s *Service) retireUnreturnedChildren(ctx context.Context, since string) ([]string, error) {
	kids, err := unreturnedChildren(ctx, s.deps.Store, since)
	if err != nil {
		return nil, err
	}
	names := []string{}
	var firstErr error
	for _, k := range kids {
		reason, err := s.retirementBlock(ctx, k.id)
		if err != nil {
			slog.Warn("herdr maintenance: cannot read child retirement guard; child kept and reconciliation deferred", "host", k.host, "bot", k.name, "error", err)
			s.deferPass(k.host)
			continue
		}
		if reason != nil {
			slog.Info("herdr maintenance: child kept by a persisted retirement guard", "host", k.host, "bot", k.name, "reason", *reason)
			continue
		}
		out, err := s.retire(ctx, k.id)
		switch {
		case err != nil:
			slog.Warn("herdr maintenance: could not retire a child; the window stays open for a retry", "host", k.host, "bot", k.name, "error", err)
			if firstErr == nil {
				firstErr = err
			}
		case out == reconcile.RetireRetired:
			slog.Info("herdr maintenance over: child never came back, retired", "bot", k.name)
			names = append(names, k.name)
		}
	}
	if firstErr != nil {
		return nil, firstErr
	}
	return names, nil
}

func (s *Service) OpenAs(ctx context.Context, minutes int64, actor, reason string) (*Window, error) {
	openedAt := db.Now()
	until := db.IsoIn(minutes * 60)
	err := s.deps.Store.Write(ctx, func(q db.CoreConn) error {
		inserted, err := affected(ctx, q, sqlOpen, openedAt, until, actor, reason)
		if err != nil {
			return err
		}
		if inserted == 0 {
			return errRollback
		}
		_, err = supervisorinbox.AddNoteTx(ctx, q, KindStart, map[string]any{"opened_at": openedAt, "until": until, "opened_by": actor, "reason": reason})
		return err
	})
	if errors.Is(err, errRollback) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	s.armExpiry(until)
	slog.Info("herdr maintenance opened", "actor", actor, "until", until, "reason", reason)
	return s.Row(ctx)
}

func (s *Service) Close(ctx context.Context, w Window, actor string, reason *string) (CloseOutcome, error) {
	return s.close(ctx, w, KindEnd, actor, reason)
}

func (s *Service) CloseAs(ctx context.Context, w Window, actor string, reason *string) ([]string, error) {
	out, err := s.Close(ctx, w, actor, reason)
	return out.Retired, err
}

func (s *Service) armExpiry(until string) {
	at, ok := rstime.ParseRFC3339(until)
	if !ok {
		return
	}
	sec, nsec := at.Split()
	wait := max(time.Unix(sec, int64(nsec)).Sub(s.deps.Clock.Now()), 0) + time.Second
	s.deps.Spawner.Go(s.deps.Lifetime, TaskName, func(ctx context.Context) {
		if s.deps.Clock.Sleep(ctx, wait) != nil {
			return
		}
		for attempt := 0; ; attempt++ {
			_, err := s.Active(ctx)
			if err == nil || ctx.Err() != nil {
				return
			}
			slog.Warn("herdr maintenance expiry check failed; retrying", "error", err, "attempt", attempt)
			if s.deps.Clock.Sleep(ctx, reconcile.RecoveryRetryDelay(attempt)) != nil {
				return
			}
		}
	})
}

func (s *Service) ArmOnStartup(ctx context.Context) {
	w, err := s.Active(ctx)
	if err == nil {
		if w != nil {
			s.armExpiry(w.Until)
		}
		return
	}
	slog.Warn("could not read herdr maintenance state; retrying in the background", "error", err)
	s.deps.Spawner.Go(s.deps.Lifetime, TaskName, func(ctx context.Context) {
		for attempt := 0; ; attempt++ {
			if s.deps.Clock.Sleep(ctx, reconcile.RecoveryRetryDelay(attempt)) != nil {
				return
			}
			w, err := s.Active(ctx)
			switch {
			case ctx.Err() != nil:
				return
			case err != nil:
				slog.Warn("still cannot read herdr maintenance state", "error", err)
			case w != nil:
				s.armExpiry(w.Until)
				return
			default:
				return
			}
		}
	})
}
