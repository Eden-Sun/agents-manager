package prompt

import (
	"context"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/herdr"
)

const stopIdleRetryAfter = 15 * time.Second

func stopMarkerAt(ctx context.Context, store *db.CoreStore, runID string) (string, bool) {
	var at string
	err := store.Read(func(q db.CoreConn) error {
		return queryRow(ctx, q, "SELECT completed_at FROM turns WHERE run_id=? AND status='failed' AND stop_reason=? ORDER BY completed_at DESC LIMIT 1", []any{runID, db.StopTurnReason}, &at)
	})
	if err != nil || at == "" {
		return "", false
	}
	return at, true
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

func stopIdlePending(ctx context.Context, store *db.CoreStore, runs Runs, run db.Run) bool {
	markerAt, found := stopMarkerAt(ctx, store, run.ID)
	if !found {
		return false
	}
	liveIdle, liveWorking := liveAgentState(ctx, runs, run)
	if liveWorking {
		return true
	}
	if liveIdle {
		return false
	}
	return !idleEvidenceAfter(run, markerAt)
}
