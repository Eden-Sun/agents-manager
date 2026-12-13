package livedebt

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestRetryOnceWaitsForARetryPassThatAlreadyReadTheDebt(t *testing.T) {
	t.Parallel()
	e := newEnv(t, "")
	first := debt("r", "base", "first")
	firstModel := "first-model"
	first.RuntimeModel = &firstModel
	second := debt("r", "first", "second")
	secondModel := "second-model"
	second.RuntimeModel = &secondModel
	e.s.memory["r"] = first

	blocked := make(chan struct{})
	var blockOnce sync.Once
	e.s.onWait = func(string) { blockOnce.Do(func() { close(blocked) }) }
	var paused atomic.Bool
	retryOnce := make(chan error, 1)
	appliedDuringPass := false
	e.s.afterRead = func(string) {
		if !paused.CompareAndSwap(false, true) {
			return
		}
		go func() { retryOnce <- e.s.RetryOnce(testCtx, "r") }()
		select {
		case err := <-retryOnce:
			if err != nil {
				t.Errorf("RetryOnce: %v", err)
				return
			}
			appliedDuringPass = true
			if reason, ok := e.s.PersistAndCommit(testCtx, second); !ok {
				t.Errorf("the newer apply failed: %s", reason)
			}
		case <-blocked:
		case <-time.After(30 * time.Second):
			t.Error("RetryOnce neither returned nor waited for the pass in flight")
		}
	}

	if _, err := e.s.Retry(testCtx, "r"); err != nil {
		t.Fatal(err)
	}
	if !appliedDuringPass {
		select {
		case err := <-retryOnce:
			if err != nil {
				t.Fatalf("RetryOnce after the pass finished: %v", err)
			}
		case <-time.After(30 * time.Second):
			t.Fatal("RetryOnce never resumed after the pass finished")
		}
		if reason, ok := e.s.PersistAndCommit(testCtx, second); !ok {
			t.Fatalf("the newer apply failed: %s", reason)
		}
	}
	if got := e.text(t, "SELECT runtime_model FROM runs WHERE id='r'"); got != secondModel {
		t.Fatalf("a retry pass that read the older debt before RetryOnce committed it put %q back over the newer runtime", got)
	}
	if got := e.text(t, "SELECT COUNT(*) FROM live_apply_debts"); got != "0" {
		t.Fatalf("debt rows left behind: %s", got)
	}
}

func TestAWaitingRetryGivesUpWhenItsContextEnds(t *testing.T) {
	t.Parallel()
	e := newEnv(t, "")
	end, err := e.s.beginPass(testCtx, "r")
	if err != nil {
		t.Fatal(err)
	}
	defer end()
	ctx, cancel := context.WithCancel(testCtx)
	e.s.onWait = func(string) { cancel() }
	if err := e.s.RetryOnce(ctx, "r"); err == nil {
		t.Fatal("a RetryOnce whose context ended while another pass ran must report it")
	}
}
