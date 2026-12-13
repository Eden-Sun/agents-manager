package runtime

import (
	"context"
	"errors"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/apibot/core"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/apibot/runner"
)

func completionOf(o core.TurnOutcome) Completion {
	switch {
	case o.IsCompleted():
		return CompletionCompleted
	case o.IsCancelled():
		return CompletionCancelled
	default:
		return CompletionFailed
	}
}

func mapJoinResult(outcome core.TurnOutcome, err error) JoinState {
	if err == nil {
		return JoinState{kind: joinJoined, completion: completionOf(outcome)}
	}
	var re core.RegistryError
	if errors.As(err, &re) && re.IsIdentityMismatch() {
		return JoinState{kind: joinJoined, err: JoinIdentityMismatch}
	}
	return JoinState{kind: joinJoined, err: JoinUnconfirmed}
}

func MapRunnerResult(halt runner.Halt, err error, cancelled bool, refusal *string) core.TurnOutcome {
	if err == nil {
		switch halt.Kind {
		case runner.HaltEndTurn, runner.HaltRefusal, runner.HaltMaxCallsReached, runner.HaltTimeLimit:
			return core.TurnCompleted()
		case runner.HaltMaxTokens:
			return core.TurnFailed("max_tokens")
		case runner.HaltOther:
			return core.TurnFailed("unknown_stop")
		default:
			return core.TurnFailed("unknown_stop")
		}
	}
	var re *runner.RunError
	if !errors.As(err, &re) {
		return core.TurnFailed("api_invalid_request")
	}
	switch re.Kind {
	case runner.ErrCancelled:
		return core.TurnCancelled()
	case runner.ErrBudget:
		return core.TurnFailed("api_bot_max_calls_reached")
	case runner.ErrJournal:
		if refusal != nil {
			return core.TurnFailed(*refusal)
		}
		return core.TurnFailed(re.Journal.Reason())
	case runner.ErrPendingUnknown:
		return core.TurnFailed("pending_unknown")
	case runner.ErrInvalidResponse:
		return core.TurnFailed("invalid_response")
	case runner.ErrModel:
	}
	var api *core.APIError
	if !errors.As(re.Model, &api) {
		return core.TurnFailed("api_invalid_request")
	}
	switch api.Code {
	case core.CodeCancelled:
		if cancelled {
			return core.TurnCancelled()
		}
		return core.TurnFailed("api_invalid_request")
	case core.CodeRateLimited:
		return core.TurnFailed("api_rate_limited")
	case core.CodeHTTP:
		return core.TurnFailed(core.FormatHTTPFailureReason(api.Status, api.Kind, api.Message, api.RequestID))
	case core.CodeStreamAborted:
		return core.TurnFailed(core.FormatStreamAbortReason(api.Kind, api.Message))
	case core.CodeTimeout:
		return core.TurnFailed("api_timeout")
	case core.CodeTransportUnknown:
		return core.TurnFailed("api_transport_unknown")
	case core.CodeTooLarge, core.CodeInvalidResponse:
		return core.TurnFailed("api_invalid_response")
	case core.CodeInvalidResponseDetail:
		return core.TurnFailed("api_invalid_response:" + api.Detail)
	case core.CodeInvalidRequest:
		return core.TurnFailed("api_invalid_request")
	default:
		return core.TurnFailed("api_invalid_request")
	}
}

func LimitStopReason(halt runner.Halt, err error) string {
	if err != nil {
		return ""
	}
	switch halt.Kind {
	case runner.HaltMaxCallsReached:
		return "max_calls"
	case runner.HaltTimeLimit:
		return "time_limit"
	case runner.HaltEndTurn, runner.HaltRefusal, runner.HaltMaxTokens, runner.HaltOther:
		return ""
	}
	return ""
}

func HourlyFuseFor(queueClass *string, scheduled bool, configured uint32) int64 {
	if queueClass != nil && *queueClass == "user" && !scheduled {
		return 0
	}
	return int64(configured)
}

func TurnDeadlines(turnTimeoutSecs uint64) (soft, hard time.Duration) {
	return time.Duration(turnTimeoutSecs*85/100) * time.Second, time.Duration(turnTimeoutSecs+120) * time.Second
}

type RunnerOutcome struct {
	Halt            runner.Halt
	Err             error
	DeadlineElapsed bool
	panicked        any
}

func (o RunnerOutcome) rethrow() RunnerOutcome {
	if o.panicked != nil {
		panic(o.panicked)
	}
	return o
}

func AwaitRunnerDeadline(run func() (runner.Halt, error), cancel context.CancelFunc, deadline time.Duration) RunnerOutcome {
	done := make(chan RunnerOutcome, 1)
	go func() {
		var out RunnerOutcome
		defer func() {
			out.panicked = recover()
			done <- out
		}()
		out.Halt, out.Err = run()
	}()
	timer := time.NewTimer(deadline)
	defer timer.Stop()
	select {
	case r := <-done:
		return r.rethrow()
	case <-timer.C:
		cancel()
		r := (<-done).rethrow()
		r.DeadlineElapsed = true
		return r
	}
}
