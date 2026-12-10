package main

import (
	"context"
	"errors"
	"net"
	"strconv"
	"strings"
	"testing"
	"time"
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

func TestAFailedRecoveryStepStartsNoLoopAndReturnsTheError(t *testing.T) {
	c := shadowCore(t, func(o *options) { o.shadowRun = true })
	buf := captureLog(c)
	ran := 0
	looped := false
	c.recover = []step{
		{order: 10, name: "boom", run: func(context.Context) error { ran++; return errors.New("boom") }},
		{order: 20, name: "after", run: func(context.Context) error { ran++; return nil }},
	}
	c.loops = []loop{{name: "keep-warm", run: func(context.Context) { looped = true }}}
	err := c.start(context.Background())
	if err == nil || !strings.Contains(err.Error(), "boom") {
		t.Fatalf("a failed step must be returned, got %v", err)
	}
	if ran != 2 {
		t.Fatalf("every step still runs so the log names every failure, ran %d", ran)
	}
	c.shutdown(nil)
	if looped || c.loopsStarted {
		t.Fatal("a failed recovery must not start any background loop")
	}
	if c.state.Startup.IsReady() {
		t.Fatal("a failed recovery step must keep startup unready")
	}
	if strings.Contains(buf.String(), "loop=keep-warm") {
		t.Fatalf("loops that never started must not be logged as started or joined:\n%s", buf.String())
	}
}

func TestServeExitsNonZeroAndClosesTheListenerWhenRecoveryFails(t *testing.T) {
	opts := shadowOptions(t)
	port := freePort(t)
	saved := afterBuild
	afterBuild = func(c *core) {
		c.recover = append(c.recover, step{order: 1, name: "planted-failure", run: func(context.Context) error { return errors.New("planted") }})
	}
	defer func() { afterBuild = saved }()
	done := make(chan error, 1)
	go func() {
		done <- serve(context.Background(), []string{"--port", strconv.Itoa(port), "--data-dir", opts.dataDir, "--shadow-db", opts.shadowDB, "--shadow-run"})
	}()
	select {
	case err := <-done:
		if err == nil || !strings.Contains(err.Error(), "planted-failure") {
			t.Fatalf("serve must fail with the recovery error, got %v", err)
		}
	case <-time.After(60 * time.Second):
		t.Fatal("serve kept running after recovery failed")
	}
	l, err := net.Listen("tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(port)))
	if err != nil {
		t.Fatalf("the listener must be closed after a failed recovery: %v", err)
	}
	l.Close()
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
