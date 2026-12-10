package main

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"strings"
	"testing"
	"time"
)

func captureLog(c *core) *bytes.Buffer {
	var buf bytes.Buffer
	c.log = slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelInfo}))
	return &buf
}

func wantLines(t *testing.T, out string, lines ...string) {
	t.Helper()
	for _, l := range lines {
		if !strings.Contains(out, l) {
			t.Errorf("shadow-run log is missing %q\n%s", l, out)
		}
	}
}

func TestShadowRunLogsEveryStepAndEveryLoopStartAndJoin(t *testing.T) {
	c := shadowCore(t, func(o *options) { o.shadowRun = true })
	buf := captureLog(c)
	c.bgWait = 200 * time.Millisecond
	release := make(chan struct{})
	defer close(release)
	c.recover = []step{
		{order: 20, name: "quota-load-cache", run: func(context.Context) error { return errors.New("boom") }},
		{order: 10, name: "external-access", run: func(context.Context) error { return nil }},
	}
	c.loops = []loop{
		{name: "keep-warm", run: func(ctx context.Context) { <-ctx.Done() }},
		{name: "status-repair", restartable: true, run: func(ctx context.Context) { <-ctx.Done() }},
		{name: "title-poller", run: func(context.Context) { <-release }},
	}
	c.start(context.Background())
	c.shutdown(nil)
	out := buf.String()
	wantLines(t, out,
		"order=10 step=external-access result=ok",
		"order=20 step=quota-load-cache result=failed error=boom",
		"loop=keep-warm restartable=false result=started",
		"loop=status-repair restartable=true result=started",
		"loop=title-poller restartable=false result=started",
		"loop=keep-warm result=joined",
		"loop=status-repair result=joined",
		"loop=title-poller result=not_joined",
	)
	if strings.Index(out, "step=external-access") > strings.Index(out, "step=quota-load-cache") {
		t.Error("steps must be logged in order")
	}
}

func TestShadowDBWithoutRunLogsNoRunEvidence(t *testing.T) {
	c := shadowCore(t, nil)
	buf := captureLog(c)
	c.start(context.Background())
	c.shutdown(nil)
	if strings.Contains(buf.String(), "shadow-run") {
		t.Fatalf("without --shadow-run nothing runs, so nothing may be reported as run:\n%s", buf.String())
	}
}
