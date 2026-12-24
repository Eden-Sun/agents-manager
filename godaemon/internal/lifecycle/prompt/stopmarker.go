package prompt

import (
	"context"
	"database/sql"
	"errors"
	"log/slog"
	"strings"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/composer"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/herdr"
)

const stopIdleRetryAfter = 15 * time.Second

func stopMarkerAt(ctx context.Context, store *db.CoreStore, runID string) (string, bool, error) {
	var at, reason *string
	var status string
	err := store.Read(func(q db.CoreConn) error {
		return queryRow(ctx, q, "SELECT completed_at, status, stop_reason FROM turns WHERE run_id=? AND NOT (status='in_flight' AND delivery='pending') ORDER BY rowid DESC LIMIT 1", []any{runID}, &at, &status, &reason)
	})
	if errors.Is(err, sql.ErrNoRows) {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	if at == nil || status != "failed" || reason == nil || *reason != db.StopTurnReason {
		return "", false, nil
	}
	return *at, true, nil
}

func idleEvidenceAfter(run db.Run, markerAt string) bool {
	return run.AgentStatus == "idle" && run.AgentStatusSince != nil && *run.AgentStatusSince > markerAt
}

func liveAgentState(ctx context.Context, runs Runs, run db.Run) (idle, working bool) {
	if runs == nil || run.PaneID == nil {
		return false, false
	}
	c, err := runs.ClientForRun(ctx, run)
	if err != nil || c == nil {
		return false, false
	}
	a, err := c.AgentGet(ctx, *run.PaneID)
	if err != nil || a == nil {
		return false, false
	}
	switch a.AgentStatus.Normalized() {
	case herdr.StatusIdle, herdr.StatusDone:
		return true, false
	case herdr.StatusWorking, herdr.StatusBlocked:
		return false, true
	case herdr.StatusUnknown:
		return false, false
	}
	return false, false
}

func screenShowsIdle(ctx context.Context, runs Runs, kind string, run db.Run) bool {
	if runs == nil || run.PaneID == nil {
		return false
	}
	c, err := runs.ClientForRun(ctx, run)
	if err != nil || c == nil {
		return false
	}
	r, err := c.PaneRead(ctx, *run.PaneID, "visible", guardReadLines)
	if err != nil {
		return false
	}
	if strings.Contains(r.Text, "esc to interrupt") {
		return false
	}
	return composer.BoxStateFor(kind, r.Text) == composer.BoxEmpty
}

func stopIdlePending(ctx context.Context, store *db.CoreStore, runs Runs, kind string, run db.Run) bool {
	markerAt, found, err := stopMarkerAt(ctx, store, run.ID)
	if err != nil {
		slog.Warn("the stop marker could not be read; holding the prompt", "run", run.ID, "error", err)
		return true
	}
	if !found {
		return false
	}
	if idleEvidenceAfter(run, markerAt) {
		return false
	}
	liveIdle, liveWorking := liveAgentState(ctx, runs, run)
	if liveIdle {
		return false
	}
	if liveWorking {
		return true
	}
	return !screenShowsIdle(ctx, runs, kind, run)
}
