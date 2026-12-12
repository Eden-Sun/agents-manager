package runner

import (
	"context"
	"errors"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/apibot/core"
)

type Model interface {
	Complete(ctx context.Context, messages []core.Message) (core.Response, error)
}

type Tools interface {
	Execute(ctx context.Context, call core.ToolCall) (output string, ok bool)
}

type Journal interface {
	Save(ctx context.Context, state *core.State) error
}

type JournalFailure string

const (
	FailCheckpointProviderMismatch JournalFailure = "checkpoint_provider_mismatch"
	FailCheckpointSerialize        JournalFailure = "checkpoint_serialize"
	FailCheckpointTooLarge         JournalFailure = "checkpoint_too_large"
	FailPendingStateChanged        JournalFailure = "pending_state_changed"
	FailEncodeFailed               JournalFailure = "encode_failed"
	FailInvalidQuote               JournalFailure = "invalid_quote"
	FailAttemptExists              JournalFailure = "attempt_exists"
	FailResponseTransitionMismatch JournalFailure = "response_transition_mismatch"
	FailFenceMismatch              JournalFailure = "fence_mismatch"
	FailStaleRevision              JournalFailure = "stale_revision"
	FailRefused                    JournalFailure = "refused"
	FailDBWriteFailed              JournalFailure = "db_write_failed"
)

func (f JournalFailure) Error() string { return string(f) }

func (f JournalFailure) Code() string { return string(f) }

func (f JournalFailure) Reason() string {
	if f == FailDBWriteFailed {
		return "journal"
	}
	return string(f)
}

type HaltKind int

const (
	HaltEndTurn HaltKind = iota + 1
	HaltRefusal
	HaltMaxTokens
	HaltMaxCallsReached
	HaltTimeLimit
	HaltOther
)

type Halt struct {
	Kind  HaltKind
	Other string
}

type ErrorKind int

const (
	ErrPendingUnknown ErrorKind = iota + 1
	ErrCancelled
	ErrBudget
	ErrJournal
	ErrInvalidResponse
	ErrModel
)

type RunError struct {
	Kind    ErrorKind
	Journal JournalFailure
	Model   error
}

func (e *RunError) Error() string {
	switch e.Kind {
	case ErrPendingUnknown:
		return "PendingUnknown"
	case ErrCancelled:
		return "Cancelled"
	case ErrBudget:
		return "Budget"
	case ErrJournal:
		return "Journal(" + string(e.Journal) + ")"
	case ErrInvalidResponse:
		return "InvalidResponse"
	case ErrModel:
		return "Model"
	}
	return "RunError"
}

func (e *RunError) Unwrap() error { return e.Model }

const (
	WrapUpNote       = "[AG Man] The time limit for this turn has been reached. Do NOT start any new action or tool call. Reply with a summary: what is done, what is not done, and how to continue."
	TwoCallsLeftNote = "[AG Man] You have 2 API calls left in this turn. Stop starting new work: write a progress summary (what is done, findings so far, what remains and how to continue) as your reply."
)

func FinalText(codec core.Codec, response core.Response) string {
	return codec.VisibleText(response)
}

type finishedTool struct {
	id     string
	output string
}

func settleInterruptedBatch(codec core.Codec, state *core.State, results *[]core.ToolResult, pushed bool, finished *finishedTool, rest []core.ToolCall, note string) {
	if finished != nil {
		*results = append(*results, core.ToolResult{CallID: finished.id, Output: finished.output + "\n[interrupted by user]", IsError: true})
		state.CompletedToolIDs[finished.id] = struct{}{}
	}
	for _, call := range rest {
		*results = append(*results, core.ToolResult{CallID: call.ID, Output: "not executed: " + note, IsError: true})
		state.CompletedToolIDs[call.ID] = struct{}{}
	}
	if len(*results) == 0 {
		return
	}
	codec.PutToolResults(state, *results, nil, pushed)
	state.ToolPending = nil
}

func Run(ctx context.Context, codec core.Codec, model Model, tools Tools, journal Journal, state *core.State, maxCalls int) (Halt, error) {
	return RunWithWrapUp(ctx, codec, model, tools, journal, state, maxCalls, func() bool { return false }, func() bool { return false })
}

func RunWithWrapUp(ctx context.Context, codec core.Codec, model Model, tools Tools, journal Journal, state *core.State, maxCalls int, userInterrupted, wrapUp func() bool) (Halt, error) {
	if state.APIPending || state.ToolPending != nil {
		return Halt{}, &RunError{Kind: ErrPendingUnknown}
	}
	if maxCalls < 1 || maxCalls > 64 || len(state.Messages) == 0 {
		return Halt{}, &RunError{Kind: ErrBudget}
	}
	if state.CompletedToolIDs == nil {
		state.CompletedToolIDs = map[string]struct{}{}
	}
	wrappingUp := false
	for callIdx := 0; callIdx <= maxCalls; callIdx++ {
		if ctx.Err() != nil {
			return Halt{}, &RunError{Kind: ErrCancelled}
		}
		if !wrappingUp && wrapUp() {
			wrappingUp = true
			codec.AppendNote(state, WrapUpNote)
		}
		if callIdx >= maxCalls && !wrappingUp {
			break
		}
		state.APIPending = true
		if err := checkpoint(ctx, journal, state); err != nil {
			return Halt{}, err
		}
		response, err := model.Complete(ctx, state.Messages)
		if err != nil {
			return Halt{}, &RunError{Kind: ErrModel, Model: err}
		}
		output, err := codec.Accept(state, response)
		if err != nil {
			return Halt{}, &RunError{Kind: ErrInvalidResponse}
		}
		calls := output.Calls
		state.APIPending = false
		state.ToolPending = nil
		if len(calls) > 0 {
			id := calls[0].ID
			state.ToolPending = &id
		}
		if err := checkpoint(ctx, journal, state); err != nil {
			return Halt{}, err
		}
		if output.Compacted {
			codec.PruneAfterCompaction(state)
			if err := checkpoint(ctx, journal, state); err != nil {
				return Halt{}, err
			}
		}
		if wrappingUp && len(calls) > 0 {
			var results []core.ToolResult
			settleInterruptedBatch(codec, state, &results, false, nil, calls, "time limit reached")
			if err := checkpoint(ctx, journal, state); err != nil {
				return Halt{}, err
			}
			return Halt{Kind: HaltTimeLimit}, nil
		}
		if len(calls) == 0 {
			if wrappingUp && output.Stop.Kind == core.StopEndTurn {
				return Halt{Kind: HaltTimeLimit}, nil
			}
			if output.ResumablePause && callIdx < maxCalls && !wrappingUp {
				continue
			}
			switch output.Stop.Kind {
			case core.StopEndTurn:
				return Halt{Kind: HaltEndTurn}, nil
			case core.StopRefusal:
				return Halt{Kind: HaltRefusal}, nil
			case core.StopMaxTokens:
				return Halt{Kind: HaltMaxTokens}, nil
			case core.StopOther:
				return Halt{Kind: HaltOther, Other: output.Stop.Other}, nil
			default:
				return Halt{Kind: HaltOther, Other: output.Stop.Other}, nil
			}
		}
		var results []core.ToolResult
		outOfTime := false
		for idx, call := range calls {
			if !userInterrupted() && wrapUp() && ctx.Err() == nil {
				pushed := len(results) > 0
				settleInterruptedBatch(codec, state, &results, pushed, nil, calls[idx:], "time limit reached")
				outOfTime = true
				break
			}
			if ctx.Err() != nil {
				if userInterrupted() {
					pushed := len(results) > 0
					settleInterruptedBatch(codec, state, &results, pushed, nil, calls[idx:], "interrupted by user")
					if err := checkpoint(ctx, journal, state); err != nil {
						return Halt{}, err
					}
				}
				return Halt{}, &RunError{Kind: ErrCancelled}
			}
			id := call.ID
			state.ToolPending = &id
			if err := checkpoint(ctx, journal, state); err != nil {
				return Halt{}, err
			}
			out, ok := tools.Execute(ctx, call)
			if ctx.Err() != nil {
				if userInterrupted() {
					pushed := len(results) > 0
					settleInterruptedBatch(codec, state, &results, pushed, &finishedTool{id: call.ID, output: out}, calls[idx+1:], "interrupted by user")
					if err := checkpoint(ctx, journal, state); err != nil {
						return Halt{}, err
					}
				}
				return Halt{}, &RunError{Kind: ErrCancelled}
			}
			results = append(results, core.ToolResult{CallID: call.ID, Output: out, IsError: !ok})
			state.CompletedToolIDs[call.ID] = struct{}{}
			codec.PutToolResults(state, results, nil, len(results) > 1)
			if err := checkpoint(ctx, journal, state); err != nil {
				return Halt{}, err
			}
		}
		if outOfTime {
			state.ToolPending = nil
			if err := checkpoint(ctx, journal, state); err != nil {
				return Halt{}, err
			}
			continue
		}
		remaining := maxCalls - (callIdx + 1)
		if remaining == 2 {
			note := TwoCallsLeftNote
			codec.PutToolResults(state, results, &note, true)
		}
		state.ToolPending = nil
		if err := checkpoint(ctx, journal, state); err != nil {
			return Halt{}, err
		}
	}
	return Halt{Kind: HaltMaxCallsReached}, nil
}

func checkpoint(ctx context.Context, journal Journal, state *core.State) error {
	save, stop := persistContext(ctx)
	defer stop()
	if err := journal.Save(save, state); err != nil {
		state.APIPending = true
		var failure JournalFailure
		if !errors.As(err, &failure) {
			failure = FailDBWriteFailed
		}
		return &RunError{Kind: ErrJournal, Journal: failure}
	}
	return nil
}
