package transcript

import (
	"context"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
)

const grokResumeLatest = "-1"

func ConsumeResume(ctx context.Context, q db.CoreConn, bot BotRow, run RunRow, reported string) (bool, error) {
	if run.ResumeSessionID == nil {
		return false, nil
	}
	expected := *run.ResumeSessionID
	latest := bot.Kind == "grok" && expected == grokResumeLatest
	mismatch := !latest && reported != expected
	if latest {
		var n int64
		if _, err := queryOne(ctx, q, `SELECT COUNT(*) FROM runs WHERE native_session_id = ? AND bot_id <> ?`, []any{reported, bot.ID}, &n); err != nil {
			return false, err
		}
		mismatch = n > 0
	}
	outcome := "verified"
	if mismatch {
		outcome = "mismatch"
	}
	res, err := q.ExecContext(ctx, `UPDATE runs SET resume_session_id = NULL, resume_outcome = ?, native_session_id = COALESCE(native_session_id, ?)
		WHERE id = ? AND resume_session_id IS NOT NULL`, outcome, reported, run.ID)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n > 0, err
}
