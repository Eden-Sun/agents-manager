package stop

import (
	"context"
	"errors"
	"log/slog"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/kinds"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/runstate"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

type APIRunKey struct {
	BotID ports.BotID
	RunID ports.RunID
}

type APITurnKey struct {
	BotID  ports.BotID
	RunID  ports.RunID
	TurnID ports.TurnID
}

type APIError string

const (
	APIBusy             APIError = "busy"
	APIIdentityMismatch APIError = "identity_mismatch"
	APIUnconfirmed      APIError = "unconfirmed"
	APIUpstream         APIError = "upstream"
	APIStorage          APIError = "storage"
)

func (e APIError) Error() string { return string(e) }

func apiCode(err error) string {
	var e APIError
	if errors.As(err, &e) {
		return string(e)
	}
	return string(APIUpstream)
}

type APIBeginStopMode struct {
	Idle     bool
	Withdraw bool
}

type APIBeginStopResult struct {
	Applied   bool
	Withdrawn []Withdrawn
}

type APIBots interface {
	RecoveryReady() bool
	BeginStop(ctx context.Context, key APIRunKey, mode APIBeginStopMode) (APIBeginStopResult, error)
	StopProof(ctx context.Context, key APIRunKey) (APIRunKey, error)
	CancelAndJoin(ctx context.Context, key APITurnKey) error
	InterruptTurn(ctx context.Context, key APITurnKey) (completed bool, err error)
	RecoverUnknown(ctx context.Context, run ports.RunID) error
}

func (s *Service) APIBeginStopTransaction(ctx context.Context, key APIRunKey, mode APIBeginStopMode, shutdown <-chan struct{}) (APIBeginStopResult, error) {
	down := func() bool {
		select {
		case <-shutdown:
			return true
		default:
			return false
		}
	}
	var result APIBeginStopResult
	if down() {
		return result, APIBusy
	}
	decided := false
	err := s.d.Store.Write(ctx, func(q db.CoreConn) error {
		var err error
		result, err = s.apiBeginStop(ctx, q, key, mode, down)
		s.race("api_begin_stop_before_commit", key.RunID)
		if down() {
			return APIBusy
		}
		decided = err == nil
		return err
	})
	if err != nil {
		var known APIError
		switch {
		case decided:
			return APIBeginStopResult{}, APIUnconfirmed
		case errors.As(err, &known):
			return APIBeginStopResult{}, known
		}
		return APIBeginStopResult{}, APIStorage
	}
	s.race("api_begin_stop_after_commit", key.RunID)
	if down() {
		return APIBeginStopResult{}, APIUnconfirmed
	}
	return result, nil
}

func (s *Service) apiBeginStop(ctx context.Context, q db.CoreConn, key APIRunKey, mode APIBeginStopMode, down func() bool) (APIBeginStopResult, error) {
	var none APIBeginStopResult
	if down() {
		return none, APIBusy
	}
	rows, err := q.QueryContext(ctx, "SELECT r.state FROM bots b JOIN runs r ON r.bot_id=b.id WHERE b.id=? AND b.kind IN "+kinds.APISQLList+" AND b.deleted_at IS NULL AND r.id=?", key.BotID, key.RunID)
	if err != nil {
		return none, APIStorage
	}
	var state string
	found := rows.Next()
	if found {
		err = rows.Scan(db.StrictDests(&state)...)
	}
	if err = errors.Join(err, rows.Err(), rows.Close()); err != nil {
		return none, APIStorage
	}
	if !found {
		return none, APIIdentityMismatch
	}
	if state != "starting" && state != "running" && state != "stopping" {
		return none, nil
	}
	if down() {
		return none, APIBusy
	}
	if mode.Idle {
		res, err := q.ExecContext(ctx, "UPDATE runs SET state='stopping' WHERE id=? AND bot_id=? AND state='running' AND agent_status='idle' AND EXISTS(SELECT 1 FROM bots b WHERE b.id=runs.bot_id AND b.kind IN "+kinds.APISQLList+" AND b.deleted_at IS NULL) AND NOT EXISTS(SELECT 1 FROM turns t WHERE t.run_id=runs.id AND t.status='in_flight') AND NOT EXISTS(SELECT 1 FROM turns t JOIN conversations c ON c.id=t.conversation_id WHERE c.bot_id=? AND t.status='queued')",
			key.RunID, key.BotID, key.BotID)
		if err != nil {
			return none, APIStorage
		}
		n, err := res.RowsAffected()
		if err != nil {
			return none, APIStorage
		}
		return APIBeginStopResult{Applied: n == 1}, nil
	}
	moved, err := runstate.Transition(ctx, q, key.RunID, runstate.Live, "stopping", nil)
	if err != nil {
		return none, APIStorage
	}
	if moved == runstate.Lost {
		return none, nil
	}
	out := APIBeginStopResult{Applied: true}
	if mode.Withdraw {
		if out.Withdrawn, err = s.d.Queue.WithdrawWaitingTx(ctx, q, key.BotID); err != nil {
			return none, APIStorage
		}
	}
	return out, nil
}

func unconfirmedStop(code string) *ports.LcError { return upstream("api_bot_stop_unconfirmed:" + code) }

func (s *Service) stopAPIBot(ctx context.Context, bot db.Bot, o options) (bool, error) {
	if o.forRestart {
		return false, conflict("api_bot_restart_unsupported", map[string]any{"bot_id": bot.ID})
	}
	if !s.d.API.RecoveryReady() {
		return false, &ports.LcError{Kind: ports.LcUnavailable, Body: map[string]any{"error": "api_startup_quarantined", "message": "修復 API bot 恢復問題後，正常重啟 daemon 再試", "retryable": true}}
	}
	run, err := s.activeRun(ctx, bot.ID)
	if err != nil {
		return false, up(err)
	}
	if run == nil {
		return false, nil
	}
	if o.onlyIfIdle && o.jobs.Refuse {
		read := s.d.Runtime.RefreshBackgroundJobs(ctx, *run, bot.Kind)
		if err := s.refuseBackgroundJobs(o.jobs, read, bot.ID, run.ID); err != nil {
			return false, err
		}
	}
	key := APIRunKey{BotID: bot.ID, RunID: run.ID}
	mode := APIBeginStopMode{Idle: o.onlyIfIdle}
	if !o.onlyIfIdle {
		mode.Withdraw = !s.d.Runtime.RestartInProgress(bot.ID)
	}
	begun, err := s.d.API.BeginStop(ctx, key, mode)
	if err != nil {
		code := apiCode(err)
		if code == string(APIUpstream) {
			code = string(APIStorage)
		}
		return false, unconfirmedStop(code)
	}
	if done, ok, err := s.afterBegin(ctx, bot.ID, run.ID, o.onlyIfIdle, runstate.Moved(begun.Applied), begun.Withdrawn); !ok {
		return done, err
	}
	turn, err := s.inFlight(ctx, run.ID)
	if err != nil {
		return false, up(err)
	}
	if turn == nil {
		proof, err := s.d.API.StopProof(ctx, key)
		if err != nil {
			slog.Warn("API bot stop did not confirm the idle runner proof", "bot", bot.ID, "run", run.ID, "error_code", apiCode(err))
			return false, unconfirmedStop(apiCode(err))
		}
		if proof != key {
			slog.Warn("API bot stop received proof for another run", "bot", bot.ID, "run", run.ID)
			return false, unconfirmedStop(string(APIIdentityMismatch))
		}
		s.race("api_stop_proof_before_recover", run.ID)
	} else if err := s.d.API.CancelAndJoin(ctx, APITurnKey{BotID: bot.ID, RunID: run.ID, TurnID: turn.ID}); err != nil {
		slog.Warn("API bot stop did not confirm the runner join", "bot", bot.ID, "run", run.ID, "turn", turn.ID, "error_code", apiCode(err))
		return false, unconfirmedStop(apiCode(err))
	}
	if s.d.API.RecoverUnknown(ctx, run.ID) != nil {
		slog.Warn("API bot stop could not recover unknown attempts", "bot", bot.ID, "run", run.ID)
		return false, unconfirmedStop("recover_unknown")
	}
	if turn != nil && s.FailInFlight(ctx, run.ID, db.StopTurnReason) != nil {
		slog.Warn("API bot stop could not settle the in-flight turn", "bot", bot.ID, "run", run.ID)
		return false, unconfirmedStop("turn_settle")
	}
	committed, err := s.commitStopped(ctx, run.ID, false)
	if err != nil {
		slog.Warn("API bot stop could not record the stopped run", "bot", bot.ID, "run", run.ID)
		s.settle.Schedule(run.ID, runstate.Settle{Kind: runstate.SettleFinishStop})
		return false, unconfirmedStop("stop_commit")
	}
	if committed == stopApplied {
		s.d.Queue.RevokeOrphanedQueuedTurns(ctx, bot.ID, "bot 已被停止")
	}
	s.notify(ctx, bot.ID)
	return true, nil
}

func (s *Service) interruptAPITurn(ctx context.Context, botID ports.BotID, run db.Run, expect *ports.TurnID, seen *arrival) error {
	turn, err := s.inFlight(ctx, run.ID)
	if err != nil {
		return up(err)
	}
	notInFlight := func(want any) error {
		return conflict("turn_not_in_flight", map[string]any{"turn_id": want, "in_flight_turn_id": turnID(turn), "esc_sent": false})
	}
	var want any
	if expect != nil {
		want = *expect
	}
	if turn == nil {
		return notInFlight(want)
	}
	if expect != nil && *expect != turn.ID {
		return notInFlight(want)
	}
	if seen != nil && seen.turn != "" && seen.turn != turn.ID {
		return notInFlight(seen.turn)
	}
	completed, err := s.d.API.InterruptTurn(ctx, APITurnKey{BotID: botID, RunID: run.ID, TurnID: turn.ID})
	switch {
	case err == nil && !completed:
		return nil
	case err == nil || errors.Is(err, APIIdentityMismatch):
		return notInFlight(turn.ID)
	}
	slog.Warn("API bot interrupt did not confirm", "bot", botID, "run", run.ID, "turn", turn.ID, "error_code", apiCode(err))
	return upstream("api_bot_interrupt_unconfirmed:" + apiCode(err))
}
