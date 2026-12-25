package queue

import (
	"context"
	"database/sql"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

const (
	runIsGone    = "它的 run 已經結束"
	runIsStopped = "bot 已被停止"
)

func runExitedWhy(reason string) string { return "run 已結束（" + reason + "）" }

func orphanNote(why string) string {
	return "排隊中的這則沒有送出：" + why + "，這顆 bot 已經沒有在跑，一併撤銷，不會再送。"
}

func whyRunEnded(ctx context.Context, q db.CoreConn, run ports.RunID) (why string, ended bool, err error) {
	rows, err := q.QueryContext(ctx, "SELECT state, exit_reason FROM runs WHERE id=?", run)
	if err != nil {
		return "", false, err
	}
	defer rows.Close()
	if !rows.Next() {
		return runIsGone, true, rows.Err()
	}
	var state string
	var reason sql.NullString
	if err := rows.Scan(db.StrictDests(&state, &reason)...); err != nil {
		return "", false, err
	}
	switch {
	case state == "stopped":
		return runIsStopped, true, rows.Err()
	case state != "exited":
		return "", false, rows.Err()
	case reason.String != "":
		return runExitedWhy(reason.String), true, rows.Err()
	}
	return runIsGone, true, rows.Err()
}

func RunEnded(ctx context.Context, q db.CoreConn, run ports.RunID) (bool, error) {
	_, ended, err := whyRunEnded(ctx, q, run)
	return ended, err
}

func RevokeForEndedRunTx(ctx context.Context, q db.CoreConn, turn ports.TurnID, run ports.RunID) (*Revoked, error) {
	why, ended, err := whyRunEnded(ctx, q, run)
	if err != nil || !ended {
		return nil, err
	}
	return RevokeQueuedTurnTx(ctx, q, turn, orphanNote(why))
}

func (s *Service) KeepsQueued(ctx context.Context, bot ports.BotID) (why string, keep bool) {
	switch {
	case s.d.OnPhone != nil && s.d.OnPhone(bot):
		return "電話模式：排著的 prompt 等 bot 回到正常再送，不當孤兒撤掉", true
	case s.d.Runs.RestartInProgress(bot):
		return "重啟中：排著的 prompt 留給新的 run，不當孤兒撤掉", true
	case s.metaDueKeepQueued(ctx, bot):
		return "Meta API 到期已停：排著的 prompt 保留不撤，等使用者調整後再送", true
	}
	return "", false
}

func (s *Service) revokeWaitersOfEndedRun(ctx context.Context, bot ports.BotID, run ports.RunID) {
	var why string
	var ended bool
	if err := s.read(func(q db.CoreConn) (err error) {
		why, ended, err = whyRunEnded(ctx, q, run)
		return err
	}); err == nil && ended {
		s.RevokeOrphanedQueuedTurns(ctx, bot, why)
	}
}
