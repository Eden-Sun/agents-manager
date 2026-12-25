package queue

import (
	"context"
	"log/slog"
	"slices"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/runstate"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

type RunExit int

const (
	ExitRecorded RunExit = iota
	ExitTurnOwed
	ExitAlreadyEnded
	ExitNotRecorded
)

type ExitProof struct {
	FromStopping bool
	At           string
}

func (s *Service) endRun(ctx context.Context, run ports.RunID, from ...string) (moved bool, err error) {
	s.untyped.mu.Lock()
	defer s.untyped.mu.Unlock()
	err = s.d.Store.Write(ctx, func(q db.CoreConn) error {
		if err := s.untyped.recordLocked(ctx, q, run); err != nil {
			return err
		}
		m, err := runstate.Transition(ctx, q, run, from, "exited", nil)
		moved = m == runstate.Applied
		return err
	})
	return moved, err
}

func (s *Service) MarkRunExited(ctx context.Context, runID ports.RunID, reason string) (RunExit, *ExitProof) {
	ctx = context.WithoutCancel(ctx)
	var run *db.Run
	if err := s.read(func(q db.CoreConn) (err error) {
		run, err = db.Fetch[db.Run](ctx, q, runID)
		return err
	}); err != nil {
		slog.Warn("run exit not recorded: could not read the run; nothing torn down", "run", runID, "reason", reason, "error", err)
		return ExitNotRecorded, nil
	}
	if run == nil || !slices.Contains(runstate.Live, run.State) {
		return ExitAlreadyEnded, nil
	}
	to, err := s.handedOffTo(ctx, run.BotID)
	if err != nil {
		slog.Warn("run exit not recorded: could not tell whether the project was handed off", "run", runID, "reason", reason, "error", err)
		return ExitNotRecorded, nil
	}
	if to != nil {
		slog.Info("run exit ignored: the project was handed off", "run", runID, "reason", reason, "handed_off_to", *to)
		return ExitAlreadyEnded, nil
	}
	if s.afterExitRead != nil {
		s.afterExitRead(runID)
	}
	fromStopping := false
	moved, err := s.endRun(ctx, runID, "starting", "running")
	if err == nil && !moved {
		fromStopping = true
		moved, err = s.endRun(ctx, runID, "stopping")
	}
	if err != nil {
		slog.Warn("run exit not recorded (DB write failed); in-flight turn, queue and watcher left as they are", "run", runID, "reason", reason, "error", err)
		s.d.Runs.ScheduleReconcileSettle(runID, run.State)
		return ExitNotRecorded, nil
	}
	if !moved {
		slog.Info("run exit: another path ended the run first (CAS lost); its cleanup is that path's", "run", runID, "reason", reason)
		return ExitAlreadyEnded, nil
	}
	proof := &ExitProof{FromStopping: fromStopping, At: db.Now()}
	if err := s.d.Store.Write(ctx, func(q db.CoreConn) error {
		_, err := q.ExecContext(ctx, "UPDATE runs SET exit_reason = ? WHERE id = ?", reason, runID)
		return err
	}); err != nil {
		slog.Warn("run exited but its exit reason could not be recorded", "run", runID, "reason", reason, "error", err)
	}
	result := ExitRecorded
	if err := s.d.Runs.FailInFlightOrOwe(ctx, runID, "run ended: "+reason); err != nil {
		slog.Warn("run exited but its in-flight turn could not be closed; owed, will be settled later", "run", runID, "reason", reason, "error", err)
		result = ExitTurnOwed
	}
	s.RevokeOrphanedQueuedTurns(ctx, run.BotID, "run 已結束（"+reason+"）")
	if run.PaneID != nil {
		if host, err := s.botHost(ctx, run.BotID); err != nil {
			slog.Warn("cannot read the host of an exited run; its pane watcher is left in place", "run", runID, "error", err)
		} else {
			s.d.Runs.UnwatchRunPane(ctx, host, *run)
		}
	}
	s.botStatusChanged(ctx, run.BotID)
	s.d.Runs.RunExited(runID, reason, *proof)
	return result, proof
}
