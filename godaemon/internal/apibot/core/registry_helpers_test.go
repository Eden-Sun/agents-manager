package core

import (
	"testing"
	"time"
)

type joinCall struct {
	outcome TurnOutcome
	err     error
}

func callAsync(fn func() (TurnOutcome, error)) <-chan joinCall {
	ch := make(chan joinCall, 1)
	go func() {
		o, err := fn()
		ch <- joinCall{outcome: o, err: err}
	}()
	return ch
}

func assertPending(t *testing.T, ch <-chan joinCall) {
	t.Helper()
	select {
	case <-ch:
		t.Fatal("join returned before the runner finished")
	default:
	}
}

func awaitCall(t *testing.T, ch <-chan joinCall) joinCall {
	t.Helper()
	select {
	case c := <-ch:
		return c
	case <-time.After(10 * time.Second):
		t.Fatal("join hit deadlock timeout")
		return joinCall{}
	}
}

func deadlockGuard(t *testing.T) {
	t.Helper()
	timer := time.AfterFunc(10*time.Second, func() { panic(t.Name() + ": deadlock timeout") })
	t.Cleanup(func() { timer.Stop() })
}

func (r *APIBotRegistry) subscribeObserver(runID string) (*registryJoin, bool) {
	slot, ok := r.lookup(runID)
	if !ok {
		return nil, false
	}
	return slot.join, true
}
