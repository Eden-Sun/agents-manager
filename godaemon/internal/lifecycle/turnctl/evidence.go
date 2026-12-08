package turnctl

import (
	"context"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/fence"
)

type NativeEvidence struct {
	SessionID *string
	TurnID    *string
}

const completeWithEvidenceSQL = "UPDATE turns SET status='completed', delivery=CASE WHEN delivery='unknown' THEN 'ok' ELSE delivery END,\n" +
	"                          delivery_verified=1,\n" +
	"                          completed_at=COALESCE(completed_at, ?), native_session_id=?, native_turn_id=?\n" +
	"          WHERE id=? AND status='in_flight' AND run_id=?"

const failWithEvidenceSQL = "UPDATE turns SET status='failed', completed_at=COALESCE(completed_at, ?), native_session_id=?, native_turn_id=?\n" +
	"          WHERE id=? AND status='in_flight' AND run_id=?"

const fencedRun = "回合不在圍籬放行的那一代 run 上"

func CompleteWithNativeEvidence(ctx context.Context, q db.CoreConn, turnID string, admitted fence.Admitted, ev NativeEvidence) (Outcome, error) {
	return closeWithEvidence(ctx, q, completeWithEvidenceSQL, "completed", "hook 收尾", turnID, admitted, ev)
}

func FailWithNativeEvidence(ctx context.Context, q db.CoreConn, turnID string, admitted fence.Admitted, ev NativeEvidence) (Outcome, error) {
	return closeWithEvidence(ctx, q, failWithEvidenceSQL, "failed", "StopFailure", turnID, admitted, ev)
}

func closeWithEvidence(ctx context.Context, q db.CoreConn, query, to, why, turnID string, admitted fence.Admitted, ev NativeEvidence) (Outcome, error) {
	if err := edge("in_flight", to, why); err != nil {
		return Outcome{}, err
	}
	done, err := cas(ctx, q, query, db.Now(), ev.SessionID, ev.TurnID, turnID, admitted.RunID())
	if err != nil {
		return Outcome{}, err
	}
	if done {
		return Outcome{Kind: Applied}, nil
	}
	return settledOrFenced(ctx, q, turnID, "in_flight", to, why, fencedRun)
}
