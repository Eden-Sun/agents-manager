package runtime

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/apibot/core"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/apibot/runner"
)

func str(s string) *string { return &s }

func modelErr(e core.APIError) error {
	return &runner.RunError{Kind: runner.ErrModel, Model: &e}
}

func failedReason(t *testing.T, o core.TurnOutcome) string {
	t.Helper()
	if !o.IsFailed() {
		t.Fatalf("expected a failure, got %v", o)
	}
	return o.FailureReason()
}

func TestMapRunnerResultHalts(t *testing.T) {
	t.Parallel()
	for _, k := range []runner.HaltKind{runner.HaltEndTurn, runner.HaltRefusal, runner.HaltMaxCallsReached, runner.HaltTimeLimit} {
		if !MapRunnerResult(runner.Halt{Kind: k}, nil, false, nil).IsCompleted() {
			t.Errorf("halt %d must complete", k)
		}
	}
	if got := failedReason(t, MapRunnerResult(runner.Halt{Kind: runner.HaltMaxTokens}, nil, false, nil)); got != "max_tokens" {
		t.Fatal(got)
	}
	if got := failedReason(t, MapRunnerResult(runner.Halt{Kind: runner.HaltOther, Other: "x"}, nil, false, nil)); got != "unknown_stop" {
		t.Fatal(got)
	}
}

func TestMapRunnerResultErrors(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name      string
		err       error
		cancelled bool
		refusal   *string
		want      string
		cancel    bool
	}{
		{name: "cancelled", err: &runner.RunError{Kind: runner.ErrCancelled}, cancel: true},
		{name: "model cancelled with token", err: modelErr(core.APIError{Code: core.CodeCancelled}), cancelled: true, cancel: true},
		{name: "model cancelled without token", err: modelErr(core.APIError{Code: core.CodeCancelled}), want: "api_invalid_request"},
		{name: "budget", err: &runner.RunError{Kind: runner.ErrBudget}, want: "api_bot_max_calls_reached"},
		{name: "journal", err: &runner.RunError{Kind: runner.ErrJournal, Journal: runner.FailCheckpointTooLarge}, want: "checkpoint_too_large"},
		{name: "journal db", err: &runner.RunError{Kind: runner.ErrJournal, Journal: runner.FailDBWriteFailed}, want: "journal"},
		{name: "journal refusal wins", err: &runner.RunError{Kind: runner.ErrJournal, Journal: runner.FailRefused}, refusal: str("api_refused"), want: "api_refused"},
		{name: "pending", err: &runner.RunError{Kind: runner.ErrPendingUnknown}, want: "pending_unknown"},
		{name: "invalid response", err: &runner.RunError{Kind: runner.ErrInvalidResponse}, want: "invalid_response"},
		{name: "rate limited", err: modelErr(core.APIError{Code: core.CodeRateLimited}), want: "api_rate_limited"},
		{name: "timeout", err: modelErr(core.APIError{Code: core.CodeTimeout}), want: "api_timeout"},
		{name: "transport", err: modelErr(core.APIError{Code: core.CodeTransportUnknown}), want: "api_transport_unknown"},
		{name: "too large", err: modelErr(core.APIError{Code: core.CodeTooLarge}), want: "api_invalid_response"},
		{name: "invalid", err: modelErr(core.APIError{Code: core.CodeInvalidResponse}), want: "api_invalid_response"},
		{name: "invalid detail", err: modelErr(core.APIError{Code: core.CodeInvalidResponseDetail, Detail: "d"}), want: "api_invalid_response:d"},
		{name: "invalid request", err: modelErr(core.APIError{Code: core.CodeInvalidRequest}), want: "api_invalid_request"},
		{name: "foreign error", err: errors.New("SENTINEL secret"), want: "api_invalid_request"},
		{name: "model foreign error", err: &runner.RunError{Kind: runner.ErrModel, Model: errors.New("SENTINEL secret")}, want: "api_invalid_request"},
	}
	for _, c := range cases {
		got := MapRunnerResult(runner.Halt{}, c.err, c.cancelled, c.refusal)
		if c.cancel {
			if !got.IsCancelled() {
				t.Errorf("%s: %v", c.name, got)
			}
			continue
		}
		if r := failedReason(t, got); r != c.want {
			t.Errorf("%s: %q want %q", c.name, r, c.want)
		}
	}
}

func TestMapRunnerResultUsesTheSharedFormattersAndNeverTheErrorText(t *testing.T) {
	t.Parallel()
	status := uint16(400)
	httpErr := modelErr(core.APIError{Code: core.CodeHTTP, Status: status, Kind: str("invalid_request_error"), Message: str("bad things"), RequestID: str("req_1")})
	got := failedReason(t, MapRunnerResult(runner.Halt{}, httpErr, false, nil))
	if want := core.FormatHTTPFailureReason(status, str("invalid_request_error"), str("bad things"), str("req_1")); got != want {
		t.Fatalf("%q want %q", got, want)
	}
	abort := modelErr(core.APIError{Code: core.CodeStreamAborted, Kind: str("overloaded_error"), Message: str("slow")})
	if got, want := failedReason(t, MapRunnerResult(runner.Halt{}, abort, false, nil)), core.FormatStreamAbortReason(str("overloaded_error"), str("slow")); got != want {
		t.Fatalf("%q want %q", got, want)
	}
	for _, e := range []core.APIError{
		{Code: core.CodeRateLimited}, {Code: core.CodeTimeout}, {Code: core.CodeTransportUnknown}, {Code: core.CodeTooLarge},
		{Code: core.CodeInvalidResponse}, {Code: core.CodeInvalidResponseDetail, Detail: "d"}, {Code: core.CodeInvalidRequest},
	} {
		if got, want := failedReason(t, MapRunnerResult(runner.Halt{}, modelErr(e), false, nil)), core.APIErrorReason(e); got != want {
			t.Errorf("code %d: %q want %q", e.Code, got, want)
		}
	}
}

func TestLimitStopReasonOnlyNamesTheTwoLimits(t *testing.T) {
	t.Parallel()
	if LimitStopReason(runner.Halt{Kind: runner.HaltMaxCallsReached}, nil) != "max_calls" || LimitStopReason(runner.Halt{Kind: runner.HaltTimeLimit}, nil) != "time_limit" {
		t.Fatal("limits")
	}
	if LimitStopReason(runner.Halt{Kind: runner.HaltEndTurn}, nil) != "" || LimitStopReason(runner.Halt{Kind: runner.HaltTimeLimit}, errors.New("x")) != "" {
		t.Fatal("only a clean halt on a limit is recorded")
	}
}

func TestUserTurnsAreNeverRateLimitedAndTheOthersFollowTheConfig(t *testing.T) {
	t.Parallel()
	user, relay := str("user"), str("relay")
	if HourlyFuseFor(user, false, 60) != 0 || HourlyFuseFor(relay, false, 60) != 60 || HourlyFuseFor(nil, false, 60) != 60 || HourlyFuseFor(user, true, 60) != 60 || HourlyFuseFor(user, false, 0) != 0 {
		t.Fatal("hourly fuse")
	}
}

func TestTurnDeadlinesAreEightyFivePercentSoftAndOneTwentySecondsPastTheLimitHard(t *testing.T) {
	t.Parallel()
	soft, hard := TurnDeadlines(1800)
	if soft != 1530*time.Second || hard != 1920*time.Second {
		t.Fatalf("%v %v", soft, hard)
	}
	soft, hard = TurnDeadlines(0)
	if soft != 0 || hard != 120*time.Second {
		t.Fatalf("%v %v", soft, hard)
	}
}

func TestTheHardDeadlineCancelsButKeepsWaitingForTheSameRunner(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	finished := make(chan struct{})
	out := AwaitRunnerDeadline(func() (runner.Halt, error) {
		<-ctx.Done()
		time.Sleep(30 * time.Millisecond)
		close(finished)
		return runner.Halt{Kind: runner.HaltEndTurn}, nil
	}, cancel, 20*time.Millisecond)
	select {
	case <-finished:
	default:
		t.Fatal("the runner must be allowed to finish after the deadline")
	}
	if !out.DeadlineElapsed || out.Halt.Kind != runner.HaltEndTurn {
		t.Fatalf("%+v", out)
	}
	fast := AwaitRunnerDeadline(func() (runner.Halt, error) { return runner.Halt{Kind: runner.HaltEndTurn}, nil }, cancel, time.Minute)
	if fast.DeadlineElapsed {
		t.Fatal("a fast runner does not trip the deadline")
	}
}

func TestMapJoinResult(t *testing.T) {
	t.Parallel()
	if s := mapJoinResult(core.TurnFailed("x"), nil); !s.JoinedOK() || s.completion != CompletionFailed {
		t.Fatal("failed")
	}
	if s := mapJoinResult(core.TurnCompleted(), core.ErrIdentityMismatch()); s.JoinedOK() || s.err != JoinIdentityMismatch {
		t.Fatal("identity mismatch")
	}
	if s := mapJoinResult(core.TurnCompleted(), core.ErrTaskPanicked()); s.err != JoinUnconfirmed {
		t.Fatal("panic")
	}
}

func TestARunnerPanicFailsTheTurnInsteadOfHangingIt(t *testing.T) {
	t.Parallel()
	registry := core.NewAPIBotRegistry()
	ticket, err := registry.SpawnTracked(core.RunTurnKey{RunID: "run", TurnID: "turn"}, func(ctx context.Context) (core.TurnOutcome, error) {
		runCtx, cancel := context.WithCancel(ctx)
		defer cancel()
		AwaitRunnerDeadline(func() (runner.Halt, error) {
			<-runCtx.Done()
			panic("runner bug")
		}, cancel, 20*time.Millisecond)
		return core.TurnCompleted(), nil
	})
	if err != nil {
		t.Fatal(err)
	}
	joined := make(chan error, 1)
	go func() {
		_, err := ticket.Join()
		joined <- err
	}()
	select {
	case err := <-joined:
		if err != core.ErrTaskPanicked() {
			t.Fatalf("join error = %v, want the registry's task-panicked error", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the turn never finished after its runner panicked")
	}
	if registry.IsActive("run") {
		t.Fatal("the run slot must be freed once the turn fails")
	}
}

func TestAFastRunnerPanicAlsoReachesTheCaller(t *testing.T) {
	t.Parallel()
	_, cancel := context.WithCancel(context.Background())
	defer cancel()
	got := make(chan any, 1)
	go func() {
		defer func() { got <- recover() }()
		AwaitRunnerDeadline(func() (runner.Halt, error) { panic("early bug") }, cancel, time.Minute)
	}()
	select {
	case p := <-got:
		if p != "early bug" {
			t.Fatalf("recovered %v, want the runner's panic", p)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("AwaitRunnerDeadline never returned after the runner panicked")
	}
}
