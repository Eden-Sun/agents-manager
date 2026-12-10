package main

import (
	"context"
	"errors"
	"testing"
)

func TestStartupStaysUnreadyUntilEveryRecoveryStepSucceeds(t *testing.T) {
	c := shadowCore(t, func(o *options) { o.shadowRun = true })
	if c.state.Startup.IsReady() {
		t.Fatal("a --shadow-run core must be unready as soon as it is built, before the listener serves")
	}
	var during []bool
	probe := func(context.Context) error { during = append(during, c.state.Startup.IsReady()); return nil }
	c.recover = []step{{order: 10, name: "a", run: probe}, {order: 20, name: "b", run: probe}}
	c.start(context.Background())
	if len(during) != 2 || during[0] || during[1] {
		t.Fatalf("Ready() must be false while recovery runs, got %v", during)
	}
	if !c.state.Startup.IsReady() {
		t.Fatal("Ready() must be true once every step finished")
	}
	c.shutdown(nil)
}

func TestAFailedRecoveryStepKeepsStartupUnready(t *testing.T) {
	c := shadowCore(t, func(o *options) { o.shadowRun = true })
	ran := 0
	c.recover = []step{
		{order: 10, name: "boom", run: func(context.Context) error { ran++; return errors.New("boom") }},
		{order: 20, name: "after", run: func(context.Context) error { ran++; return nil }},
	}
	c.start(context.Background())
	if ran != 2 {
		t.Fatalf("a failed step must not stop the later ones, ran %d", ran)
	}
	if c.state.Startup.IsReady() {
		t.Fatal("a failed recovery step must keep startup unready")
	}
	c.shutdown(nil)
}

func TestACancelledStartupStaysUnready(t *testing.T) {
	c := shadowCore(t, func(o *options) { o.shadowRun = true })
	ctx, cancel := context.WithCancel(context.Background())
	c.recover = []step{{order: 10, name: "cancel", run: func(context.Context) error { cancel(); return nil }}, {order: 20, name: "never", run: func(context.Context) error { t.Error("ran after cancel"); return nil }}}
	c.start(ctx)
	if c.state.Startup.IsReady() {
		t.Fatal("shutdown during recovery must not flip startup to ready")
	}
	c.shutdown(nil)
}

func TestShadowDBWithoutRunLeavesStartupReady(t *testing.T) {
	c := shadowCore(t, nil)
	c.start(context.Background())
	if !c.state.Startup.IsReady() {
		t.Fatal("--shadow-db alone runs no recovery, so it must not hold the 503 gate")
	}
}
