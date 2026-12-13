package lateproof

import (
	"context"
	"fmt"
	"log/slog"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/delivery"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/rstime"
)

var formatNames = map[delivery.LogFormat]string{delivery.LogClaude: "claude", delivery.LogCodex: "codex", delivery.LogAgy: "agy"}

func parseFormat(s string) (delivery.LogFormat, bool) {
	for f, n := range formatNames {
		if n == s {
			return f, true
		}
	}
	return 0, false
}

func (s *Service) write(ctx context.Context, fn func(q db.CoreConn) error) error {
	return s.d.Store.Write(ctx, fn)
}

func (s *Service) PersistPending(ctx context.Context, run ports.RunID, p Pending) error {
	return s.PersistPendingAt(ctx, run, p, db.Now())
}

func (s *Service) PersistPendingAt(ctx context.Context, run ports.RunID, p Pending, now string) error {
	var turn string
	err := s.write(ctx, func(q db.CoreConn) error {
		rows, err := q.QueryContext(ctx, "SELECT id FROM turns WHERE run_id = ? AND status = 'in_flight' AND delivery IN ('pending','unknown','ok') ORDER BY created_at DESC LIMIT 1", run)
		if err != nil {
			return err
		}
		found := rows.Next()
		if found {
			err = rows.Scan(db.StrictDests(&turn)...)
		} else {
			err = rows.Err()
		}
		rows.Close()
		if err != nil {
			return err
		}
		if !found {
			return fmt.Errorf("late proof has no in-flight turn for run %s", run)
		}
		at, ok := rstime.ParseRFC3339(now)
		if !ok {
			return fmt.Errorf("parse late proof created_at")
		}
		expires := at.Add(DurableTTL).ISOMillis()
		var kind string
		var format, path, session *string
		switch p.Proof.Kind {
		case delivery.ProofEchoRow:
			kind = "echo_row"
		case delivery.ProofUnverified:
			kind = "unverified"
		case delivery.ProofTranscript:
			kind = "transcript"
			f, pa, se := formatNames[p.Proof.Format], p.Proof.Path, p.Proof.SessionID
			format, path, session = &f, &pa, &se
		}
		if err := pruneDurable(ctx, q, now); err != nil {
			return err
		}
		if _, err := q.ExecContext(ctx, `INSERT INTO late_proof_pending
             (turn_id, run_id, kind, pane, proof_kind, proof_format, proof_path, proof_session_id,
              proof_offset, baseline, prompt_text, since, created_at, expires_at)
         VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
         ON CONFLICT(run_id) DO UPDATE SET
             turn_id=excluded.turn_id, kind=excluded.kind, pane=excluded.pane, proof_kind=excluded.proof_kind,
             proof_format=excluded.proof_format, proof_path=excluded.proof_path,
             proof_session_id=excluded.proof_session_id, proof_offset=excluded.proof_offset,
             baseline=excluded.baseline, prompt_text=excluded.prompt_text, since=excluded.since,
             created_at=excluded.created_at, expires_at=excluded.expires_at`,
			turn, run, p.Kind, p.Pane, kind, format, path, session, int64(min(p.Offset, 1<<63-1)), int64(p.Baseline),
			p.Text, p.Since, now, expires); err != nil {
			return err
		}
		_, err = q.ExecContext(ctx, `DELETE FROM late_proof_pending WHERE turn_id IN (
             SELECT turn_id FROM late_proof_pending ORDER BY created_at DESC, turn_id DESC LIMIT -1 OFFSET ?)`, MaxPending)
		return err
	})
	if err != nil {
		return err
	}
	s.mu.Lock()
	s.reg.bind(run, turn)
	s.mu.Unlock()
	return nil
}

func pruneDurable(ctx context.Context, q db.CoreConn, now string) error {
	_, err := q.ExecContext(ctx, `DELETE FROM late_proof_pending AS p
          WHERE p.expires_at <= ?
             OR NOT EXISTS (
                 SELECT 1 FROM turns t JOIN runs r ON r.id = p.run_id
                  WHERE t.id = p.turn_id AND t.run_id = p.run_id
                    AND t.status = 'in_flight' AND t.delivery IN ('pending','unknown','ok')
                    AND r.state = 'running' AND r.pane_id = p.pane)`, now)
	return err
}

func (s *Service) deleteDurableForTurn(ctx context.Context, turn ports.TurnID) error {
	return s.write(ctx, func(q db.CoreConn) error {
		_, err := q.ExecContext(ctx, "DELETE FROM late_proof_pending WHERE turn_id = ?", turn)
		return err
	})
}

func (s *Service) deleteOrLog(ctx context.Context, run, turn string) {
	if err := s.deleteDurableForTurn(ctx, turn); err != nil {
		slog.Warn("could not delete a stale durable late proof; continuing startup restore", "run", run, "turn", turn, "error", err)
	}
}

type durableRow struct {
	turn, run, bot, kind, pane, proofKind string
	format, path, session                 *string
	offset, baseline                      int64
	text, since                           string
}

func (s *Service) loadDurable(ctx context.Context, query string, args ...any) ([]durableRow, error) {
	var out []durableRow
	err := s.d.Store.Read(func(q db.CoreConn) error {
		rows, err := q.QueryContext(ctx, query, args...)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var r durableRow
			if err := rows.Scan(db.StrictDests(&r.turn, &r.run, &r.bot, &r.kind, &r.pane, &r.proofKind, &r.format, &r.path, &r.session,
				&r.offset, &r.baseline, &r.text, &r.since)...); err != nil {
				return err
			}
			out = append(out, r)
		}
		return rows.Err()
	})
	return out, err
}

func (s *Service) pendingOf(r durableRow) (Pending, error) {
	var proof delivery.Proof
	switch r.proofKind {
	case "echo_row":
		proof.Kind = delivery.ProofEchoRow
	case "unverified":
		proof.Kind = delivery.ProofUnverified
	case "transcript":
		if r.format == nil || r.path == nil || r.session == nil {
			return Pending{}, fmt.Errorf("incomplete durable transcript proof for run %s turn %s", r.run, r.turn)
		}
		f, ok := parseFormat(*r.format)
		if !ok {
			return Pending{}, fmt.Errorf("unknown durable transcript format %s", *r.format)
		}
		proof = delivery.Proof{Kind: delivery.ProofTranscript, Format: f, Path: *r.path, SessionID: *r.session}
	default:
		return Pending{}, fmt.Errorf("unknown durable proof kind %s", r.proofKind)
	}
	return NewPending(r.kind, r.pane, proof, uint64(max(r.offset, 0)), int(max(r.baseline, 0)), r.text, r.since, s.d.Clock.MonoNow()), nil
}

func (s *Service) RecoverAtStartup(ctx context.Context) (int, error) {
	return s.RecoverAtStartupAt(ctx, db.Now())
}

func (s *Service) RecoverAtStartupAt(ctx context.Context, now string) (int, error) {
	if err := s.write(ctx, func(q db.CoreConn) error { return pruneDurable(ctx, q, now) }); err != nil {
		return 0, err
	}
	rows, err := s.loadDurable(ctx, `SELECT p.turn_id, p.run_id, r.bot_id, p.kind, p.pane, p.proof_kind,
                p.proof_format, p.proof_path, p.proof_session_id, p.proof_offset, p.baseline, p.prompt_text, p.since
           FROM late_proof_pending p
           JOIN runs r ON r.id = p.run_id
           JOIN turns t ON t.id = p.turn_id AND t.run_id = p.run_id
          WHERE p.expires_at > ? AND r.state = 'running' AND r.pane_id = p.pane
            AND t.status = 'in_flight' AND t.delivery = 'unknown'
          ORDER BY p.created_at DESC
          LIMIT ?`, now, MaxPending)
	if err != nil {
		return 0, err
	}
	restored := 0
	for _, r := range rows {
		pending, err := s.pendingOf(r)
		if err != nil {
			slog.Warn("discarding unusable durable late proof", "run", r.run, "turn", r.turn, "error", err)
			s.deleteOrLog(ctx, r.run, r.turn)
			continue
		}
		if delivery.SameSession(ctx, s.d.Store, r.run, pending.Proof) == delivery.SessionChanged {
			slog.Info("discarding durable late proof: the session changed before restart", "run", r.run, "turn", r.turn)
			s.deleteOrLog(ctx, r.run, r.turn)
			continue
		}
		s.armPending(r.run, r.bot, r.turn, pending)
		restored++
	}
	return restored, nil
}

func (s *Service) restoreOwedFromDurableAt(ctx context.Context, run, bot, turn, now string) (bool, error) {
	rows, err := s.loadDurable(ctx, `SELECT p.turn_id, p.run_id, ?, p.kind, p.pane, p.proof_kind, p.proof_format, p.proof_path, p.proof_session_id,
                p.proof_offset, p.baseline, p.prompt_text, p.since
           FROM late_proof_pending p JOIN turns t ON t.id = p.turn_id
          WHERE p.run_id = ? AND p.turn_id = ? AND p.expires_at > ?
            AND t.status = 'in_flight' AND t.delivery = 'unknown'`, bot, run, turn, now)
	if err != nil || len(rows) == 0 {
		return false, err
	}
	p, err := s.pendingOf(rows[0])
	if err != nil {
		return false, err
	}
	s.armPending(run, bot, turn, p)
	return true, nil
}
