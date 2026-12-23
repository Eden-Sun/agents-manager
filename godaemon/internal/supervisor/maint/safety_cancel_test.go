package maint

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync/atomic"
	"testing"
)

type cancelAfter struct {
	context.Context
	cancel context.CancelFunc
	calls  atomic.Int64
	limit  int64
}

func (c *cancelAfter) Done() <-chan struct{} {
	if c.limit > 0 && c.calls.Add(1) > c.limit {
		c.cancel()
	}
	return c.Context.Done()
}

func newCancelAfter(limit int64) *cancelAfter {
	ctx, cancel := context.WithCancel(context.Background())
	return &cancelAfter{Context: ctx, cancel: cancel, limit: limit}
}

func captureWarnings(t *testing.T) *bytes.Buffer {
	t.Helper()
	var buf bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelWarn})))
	t.Cleanup(func() { slog.SetDefault(prev) })
	return &buf
}

func TestSafetyStopsAtCancellationInsteadOfReportingEveryBotUnreadable(t *testing.T) {
	s := shadowStore(t, "")
	d := deps(s)
	probe := newCancelAfter(1 << 40)
	if _, err := d.Safety(probe, nil, nil, nil); err != nil {
		t.Fatal(err)
	}
	beforeLoop := probe.calls.Load()
	for i := 0; i < 20; i++ {
		seedBotFor(t, s, fmt.Sprintf("bot-%02d", i))
	}
	logs := captureWarnings(t)
	ctx := newCancelAfter(beforeLoop + 4)
	out, err := d.Safety(ctx, nil, nil, nil)
	if !errors.Is(err, context.Canceled) || out != nil {
		t.Fatalf("a cancelled probe must return the cancellation and no verdict: out=%v err=%v", out, err)
	}
	if got := strings.Count(logs.String(), "safety probe could not read"); got != 0 {
		t.Fatalf("cancellation is not an unreadable bot, yet %d warnings were logged:\n%s", got, logs.String())
	}
}

func TestSafetyStillReportsABotItCannotReadWhenNothingWasCancelled(t *testing.T) {
	s := shadowStore(t, "")
	seedBotFor(t, s, "bot-a")
	execSQL(t, s, "INSERT INTO runs (id, bot_id, state, agent_status, started_at) VALUES ('run-a','bot-a','running','idle','not-a-time')")
	execSQL(t, s, "UPDATE runs SET adopted = 'broken' WHERE id = 'run-a'")
	logs := captureWarnings(t)
	out, err := deps(s).Safety(context.Background(), nil, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	unreadable, _ := out["unreadable"].([]map[string]any)
	if len(unreadable) != 1 || out["safe"] != false || !strings.Contains(logs.String(), "safety probe could not read this bot's run") {
		t.Fatalf("an unreadable run must still block the window: out=%v logs=%s", out, logs.String())
	}
}
