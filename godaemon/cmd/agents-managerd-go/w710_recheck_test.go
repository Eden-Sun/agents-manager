package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	observe "github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/recheck"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/runners/recheck"
)

func TestWiredRecheckLooksUpTheBotBeforeDeliveryDeps(t *testing.T) {
	w := l12Core(t, l48Queued)
	l48Live(t, w)
	w.lcSend.peers.LocalTranscriptAllowed = nil
	h := w7Handler(t, w.core)
	check := func(bot string) *httptest.ResponseRecorder {
		return w7Call(h, http.MethodPost, "/api/bots/"+bot+"/recheck-status", "{}")
	}
	if body := w7JSON(t, check("absent"), http.StatusNotFound); body["what"] != "bot" {
		t.Fatalf("missing bot: %v", body)
	}
	if body := w7JSON(t, check("b"), http.StatusServiceUnavailable); body["what"] != "lcSend.peers.LocalTranscriptAllowed" {
		t.Fatalf("missing delivery dependency: %v", body)
	}
	l12Want(t, "untouched turns", l12Rows(t, w.core, "SELECT id||' '||status||' '||delivery FROM turns"), "q queued pending")
	l12Want(t, "pane sends", w.pane.got())
}

type w710Host struct {
	recheckEnv
	entered chan struct{}
	resume  chan struct{}
	calls   atomic.Int32
}

func (h *w710Host) ReconcileHost(ctx context.Context, _ string) error {
	if h.calls.Add(1) == 1 {
		close(h.entered)
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-h.resume:
		}
	}
	return nil
}

type w710Observer struct {
	calls atomic.Int32
}

func (o *w710Observer) Observe(context.Context, observe.Bot, db.Run) (observe.Observed, error) {
	o.calls.Add(1)
	return observe.FromFinding(observe.Finding{Outcome: observe.Idle, Reason: "idle"}), nil
}

func TestConcurrentWiredRechecksOnlyObserveOneRequest(t *testing.T) {
	w := l12Core(t, "")
	l48Live(t, w)
	host := &w710Host{recheckEnv: recheckEnv{w.core}, entered: make(chan struct{}), resume: make(chan struct{})}
	observer := &w710Observer{}
	runner, err := recheck.New(recheck.Deps{
		Store: w.store, Locks: w.rt.BotLock, Tasks: w.rt.BgTasks, Lifetime: w.lifetime(), Host: host,
		Observer: observer, Warnings: w.api.recheck.warnings, Jobs: w.lcRun.counts,
	})
	if err != nil {
		t.Fatal(err)
	}
	w.api.recheck.runner = runner
	h := w7Handler(t, w.core)
	check := func() *httptest.ResponseRecorder {
		return w7Call(h, http.MethodPost, "/api/bots/b/recheck-status", "{}")
	}
	done := make(chan *httptest.ResponseRecorder, 1)
	go func() { done <- check() }()
	ctx, cancel := context.WithTimeout(context.Background(), l6Deadline)
	defer cancel()
	select {
	case <-host.entered:
	case got := <-done:
		t.Fatalf("first request returned before it could be held: %d %s", got.Code, got.Body)
	case <-ctx.Done():
		t.Fatal("first request did not reach reconcile")
	}
	second := check()
	close(host.resume)
	select {
	case first := <-done:
		if body := w7JSON(t, first, http.StatusOK); body["outcome"] != "idle" {
			t.Fatalf("first result: %v", body)
		}
	case <-ctx.Done():
		t.Fatal("first request did not finish")
	}
	if body := w7JSON(t, second, http.StatusConflict); body["reason"] != "recheck_busy" {
		t.Fatalf("second result: %v", body)
	}
	if n := observer.calls.Load(); n != 1 || host.calls.Load() != 1 {
		t.Fatalf("observe calls=%d reconcile calls=%d", n, host.calls.Load())
	}
	l12Stop(t, w)
}
