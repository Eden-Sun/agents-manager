package lateproof

import (
	"context"
	"log/slog"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/delivery"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

type Look int

const (
	LookSubmitted Look = iota
	LookActive
	LookWait
	LookStop
)

func (s *Service) fetchTurn(ctx context.Context, turn ports.TurnID) (status, deliv string, run *string, found bool, err error) {
	err = s.d.Store.Read(func(q db.CoreConn) error {
		rows, err := q.QueryContext(ctx, "SELECT status, delivery, run_id FROM turns WHERE id = ?", turn)
		if err != nil {
			return err
		}
		defer rows.Close()
		if !rows.Next() {
			return rows.Err()
		}
		found = true
		return rows.Scan(db.StrictDests(&status, &deliv, &run)...)
	})
	return
}

func (s *Service) Look(ctx context.Context, bot ports.BotID, turn ports.TurnID, p Pending) Look {
	status, deliv, runID, found, err := s.fetchTurn(ctx, turn)
	if err != nil {
		return LookWait
	}
	if !found || runID == nil || status != "in_flight" || deliv != "unknown" {
		return LookStop
	}
	var run *db.Run
	if err := s.d.Store.Read(func(q db.CoreConn) (err error) {
		run, err = db.Fetch[db.Run](ctx, q, *runID)
		return err
	}); err != nil {
		return LookWait
	}
	if run == nil || run.State != "running" || run.PaneID == nil || *run.PaneID != p.Pane {
		return LookStop
	}
	switch delivery.SameSession(ctx, s.d.Store, *runID, p.Proof) {
	case delivery.SessionSame:
	case delivery.SessionChanged:
		return LookStop
	case delivery.SessionUnavailable:
		return LookWait
	}
	client, err := s.d.Host.ClientFor(ctx, *run)
	if err != nil {
		return LookWait
	}
	screen, err := client.ReadComposer(ctx, p.Pane)
	if err != nil {
		return LookWait
	}
	n, err := s.d.Host.Evidence(ctx, p.Kind, p.Proof, p.Offset, screen, p.Text)
	if err != nil {
		return LookWait
	}
	if n > p.Baseline {
		return LookSubmitted
	}
	if !s.d.Host.BoxEmpty(p.Kind, screen, p.Text) {
		return LookWait
	}
	working := run.AgentStatus == "working"
	hooks := s.d.Host.HasHookActivity(ctx, bot, p.Since, turn)
	spinner := false
	if !working && !hooks {
		if text, err := client.ReadVisible(ctx, p.Pane, 60); err == nil {
			spinner = s.d.Host.IsScreenBusy(text)
		}
	}
	if working || hooks || spinner {
		return LookActive
	}
	return LookWait
}

func (s *Service) Promote(ctx context.Context, turn ports.TurnID, how delivery.Delivered) (bool, error) {
	rec, ok := how.Record()
	if !ok || how.Kind == delivery.DeliveredNone {
		return false, nil
	}
	moved := false
	err := s.write(ctx, func(q db.CoreConn) error {
		res, err := q.ExecContext(ctx, `UPDATE turns SET delivery = ?, delivery_verified = ?, auto_resend = ?,
                resend_count = MAX(resend_count, ?)
          WHERE id = ? AND status = 'in_flight' AND delivery = 'unknown'`,
			rec.Stored, b2i(rec.Verified), b2i(rec.AutoResend), maxResends, turn)
		if err != nil {
			return err
		}
		n, err := res.RowsAffected()
		moved = n > 0
		return err
	})
	return moved, err
}

func b2i(b bool) int64 {
	if b {
		return 1
	}
	return 0
}

func (s *Service) Watch(ctx context.Context, run ports.RunID, bot ports.BotID, turn ports.TurnID, p Pending) *delivery.Delivered {
	how := s.watchLoop(ctx, run, bot, turn, p)
	if how != nil {
		_ = s.deleteDurableForTurn(ctx, turn)
	}
	return how
}

func (s *Service) watchLoop(ctx context.Context, run ports.RunID, bot ports.BotID, turn ports.TurnID, p Pending) *delivery.Delivered {
	for i := 0; i < s.d.Times; i++ {
		if err := s.d.Clock.Sleep(ctx, s.d.Every); err != nil || ctx.Err() != nil {
			return nil
		}
		var how delivery.Delivered
		switch s.Look(ctx, bot, turn, p) {
		case LookSubmitted:
			how = delivery.Delivered{Kind: delivery.Submitted}
		case LookActive:
			how = delivery.Delivered{Kind: delivery.Unverified}
		case LookWait:
			continue
		case LookStop:
			return nil
		}
		moved, err := s.Promote(ctx, turn, how)
		if err != nil {
			slog.Warn("送達狀態未知的回合升級寫不進去，下一輪再試", "turn", turn, "error", err)
			continue
		}
		if !moved {
			return nil
		}
		slog.Info("送達狀態未知的回合背景補到了證據：升成 ok、解鎖", "run", run, "turn", turn, "how", how.Kind)
		s.d.Host.EmitTurn(ctx, turn)
		s.d.Host.ArmStall(ctx, run, bot, turn)
		s.d.Host.ArmProgress(ctx, run, bot, turn)
		return &how
	}
	return nil
}
