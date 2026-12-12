package core

import (
	"context"
	"fmt"
	"log/slog"
	"sync"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/gosafe"
)

type turnOutcomeKind int

const (
	turnCompleted turnOutcomeKind = iota + 1
	turnCancelled
	turnFailed
)

type TurnOutcome struct {
	kind   turnOutcomeKind
	reason string
}

func TurnCompleted() TurnOutcome { return TurnOutcome{kind: turnCompleted} }

func TurnCancelled() TurnOutcome { return TurnOutcome{kind: turnCancelled} }

func TurnFailed(reason string) TurnOutcome { return TurnOutcome{kind: turnFailed, reason: reason} }

type registryErrorKind int

const (
	errAlreadyRunning registryErrorKind = iota + 1
	errNotFound
	errTaskPanicked
	errChannelClosedEarly
	errJoinFailed
	errIdentityMismatch
)

type RegistryError struct {
	kind           registryErrorKind
	existingTurnID string
}

func ErrNotFound() RegistryError { return RegistryError{kind: errNotFound} }

func ErrTaskPanicked() RegistryError { return RegistryError{kind: errTaskPanicked} }

func ErrChannelClosedEarly() RegistryError { return RegistryError{kind: errChannelClosedEarly} }

func ErrJoinFailed() RegistryError { return RegistryError{kind: errJoinFailed} }

func ErrIdentityMismatch() RegistryError { return RegistryError{kind: errIdentityMismatch} }

func (e RegistryError) IsIdentityMismatch() bool { return e.kind == errIdentityMismatch }

func ErrAlreadyRunning(existingTurnID string) RegistryError {
	return RegistryError{kind: errAlreadyRunning, existingTurnID: existingTurnID}
}

type RunTurnKey struct {
	RunID  string
	TurnID string
}

type stopKind int

const (
	stopNoLiveRunner stopKind = iota + 1
	stopJoined
)

type RunStopJoin struct {
	kind    stopKind
	turnID  string
	outcome TurnOutcome
}

type joinResult struct {
	outcome TurnOutcome
	err     error
}

type registryJoin struct {
	done   chan struct{}
	result *joinResult
}

func (j *registryJoin) finish(res joinResult) {
	j.result = &res
	close(j.done)
}

func (j *registryJoin) wait() (TurnOutcome, error) {
	<-j.done
	if j.result == nil {
		return TurnOutcome{}, ErrChannelClosedEarly()
	}
	return j.result.outcome, j.result.err
}

type activeSlot struct {
	turnID    string
	cancel    context.CancelFunc
	cancelled <-chan struct{}
	join      *registryJoin
}

type registryState struct {
	mu    sync.Mutex
	slots map[string]*activeSlot
}

type APIBotRegistry struct {
	state *registryState
}

func NewAPIBotRegistry() *APIBotRegistry {
	return &APIBotRegistry{state: &registryState{slots: map[string]*activeSlot{}}}
}

type RunTicket struct {
	cancel context.CancelFunc
	join   *registryJoin
}

func (t *RunTicket) Cancel() { t.cancel() }

func (t *RunTicket) Join() (TurnOutcome, error) { return t.join.wait() }

func runGuarded(ctx context.Context, task func(context.Context) (TurnOutcome, error)) (outcome TurnOutcome, err error) {
	defer func() {
		if r := recover(); r != nil {
			slog.Error("api bot runner panicked", "panic_type", TypeLabel(fmt.Sprintf("%T", r)))
			outcome, err = TurnOutcome{}, ErrTaskPanicked()
		}
	}()
	return task(ctx)
}

func (r *APIBotRegistry) SpawnTracked(key RunTurnKey, task func(context.Context) (TurnOutcome, error)) (*RunTicket, error) {
	st := r.state
	st.mu.Lock()
	defer st.mu.Unlock()
	if existing, ok := st.slots[key.RunID]; ok {
		return nil, ErrAlreadyRunning(existing.turnID)
	}

	ctx, cancel := context.WithCancel(context.Background())
	join := &registryJoin{done: make(chan struct{})}
	go func() {
		defer gosafe.Recover("core.APIBotRegistry.SpawnTracked")
		res := joinResult{err: ErrJoinFailed()}
		defer func() {
			st.mu.Lock()
			if slot, ok := st.slots[key.RunID]; ok && slot.turnID == key.TurnID {
				delete(st.slots, key.RunID)
			}
			st.mu.Unlock()
			cancel()
			join.finish(res)
		}()
		outcome, err := runGuarded(ctx, task)
		res = joinResult{outcome: outcome, err: err}
	}()

	st.slots[key.RunID] = &activeSlot{turnID: key.TurnID, cancel: cancel, cancelled: ctx.Done(), join: join}
	return &RunTicket{cancel: cancel, join: join}, nil
}

func (r *APIBotRegistry) IsActive(runID string) bool {
	r.state.mu.Lock()
	defer r.state.mu.Unlock()
	_, ok := r.state.slots[runID]
	return ok
}

func (r *APIBotRegistry) CancelSignalled(runID string) bool {
	slot, ok := r.lookup(runID)
	if !ok {
		return false
	}
	select {
	case <-slot.cancelled:
		return true
	default:
		return false
	}
}

func (r *APIBotRegistry) CancelAndJoin(runID string) (TurnOutcome, error) {
	slot, ok := r.lookup(runID)
	if !ok {
		return TurnOutcome{}, ErrNotFound()
	}
	slot.cancel()
	return slot.join.wait()
}

func (r *APIBotRegistry) StopAndJoinRun(runID string) (RunStopJoin, error) {
	slot, ok := r.lookup(runID)
	if !ok {
		return RunStopJoin{kind: stopNoLiveRunner}, nil
	}
	slot.cancel()
	outcome, err := slot.join.wait()
	if err != nil {
		return RunStopJoin{}, err
	}
	return RunStopJoin{kind: stopJoined, turnID: slot.turnID, outcome: outcome}, nil
}

func (r *APIBotRegistry) lookup(runID string) (*activeSlot, bool) {
	r.state.mu.Lock()
	defer r.state.mu.Unlock()
	slot, ok := r.state.slots[runID]
	return slot, ok
}

func (o TurnOutcome) IsCompleted() bool { return o.kind == turnCompleted }

func (o TurnOutcome) IsCancelled() bool { return o.kind == turnCancelled }

func (o TurnOutcome) IsFailed() bool { return o.kind == turnFailed }

func (o TurnOutcome) FailureReason() string { return o.reason }

func (j RunStopJoin) NoLiveRunner() bool { return j.kind == stopNoLiveRunner }

func (j RunStopJoin) TurnID() string { return j.turnID }

func (j RunStopJoin) Outcome() TurnOutcome { return j.outcome }
