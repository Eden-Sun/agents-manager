package portstest

import (
	"context"
	"errors"
	"net/http"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

var (
	_ ports.Clock               = (*FakeClock)(nil)
	_ ports.DBContext           = (*FakeDBContext)(nil)
	_ ports.BotLock             = (*FakeBotLock)(nil)
	_ ports.EventSink           = (*FakeEventSink)(nil)
	_ ports.TurnEvents          = (*FakeTurnEvents)(nil)
	_ ports.HostRuntime         = (*FakeHostRuntime)(nil)
	_ ports.HerdrPort           = (*FakeHerdrPort)(nil)
	_ ports.RunPaneReader       = (*FakeRunPaneReader)(nil)
	_ ports.StyledRunPaneReader = (*FakeRunPaneReader)(nil)
	_ ports.HostExecPort        = (*FakeHostExecPort)(nil)
	_ ports.TranscriptAccess    = (*FakeTranscriptAccess)(nil)
	_ ports.PaneProbe           = (*FakePaneProbe)(nil)
	_ ports.ProcEnv             = (*FakeProcEnv)(nil)
	_ ports.KindProbe           = (*FakeKindProbe)(nil)
	_ ports.CaptureParser       = (*FakeCaptureParser)(nil)
	_ ports.QuotaAccess         = (*FakeQuotaAccess)(nil)
	_ ports.SystemMessageWriter = (*FakeSystemMessageWriter)(nil)
	_ ports.BgTasks             = (*FakeBgTasks)(nil)
	_ ports.RuntimeMeta         = (*FakeRuntimeMeta)(nil)
)

func TestClockAdvanceFiresTimersAndSleepHonorsCancel(t *testing.T) {
	clk := NewFakeClock(10_000)
	start := clk.MonoNow()
	tm := clk.NewTimer(500 * time.Millisecond)
	afterCh := clk.After(1 * time.Second)

	sleepDone := make(chan error, 1)
	go func() {
		sleepDone <- clk.Sleep(context.Background(), 500*time.Millisecond)
	}()
	time.Sleep(10 * time.Millisecond)

	clk.Advance(499 * time.Millisecond)
	select {
	case <-tm.C():
		t.Fatal("timer fired too early")
	default:
	}

	clk.Advance(1 * time.Millisecond)
	select {
	case <-tm.C():
	default:
		t.Fatal("timer should have fired at 500ms")
	}
	if err := <-sleepDone; err != nil {
		t.Fatalf("Sleep failed: %v", err)
	}
	if got := clk.Since(start); got != 500*time.Millisecond {
		t.Fatalf("Since=%v want 500ms", got)
	}

	clk.Advance(500 * time.Millisecond)
	select {
	case <-afterCh:
	default:
		t.Fatal("After should have fired at 1s")
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	err := clk.Sleep(ctx, 10*time.Second)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context.Canceled, got %v", err)
	}
}

func TestBotLockHonorsContextCancel(t *testing.T) {
	lock := NewFakeBotLock()
	g, err := lock.LockBot(context.Background(), "bot-1")
	if err != nil {
		t.Fatalf("first lock: %v", err)
	}
	defer g.Unlock()

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	_, err = lock.LockBot(ctx, "bot-1")
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("expected context.DeadlineExceeded, got %v", err)
	}
	if !errors.Is(err, &ports.PortError{Kind: ports.PortUnavailable}) {
		t.Fatalf("expected PortUnavailable, got %v", err)
	}
}

func TestHerdrQueueSubscribeAndCallLogOrdering(t *testing.T) {
	log := NewCallLog()
	herdr := NewFakeHerdrPort(log)
	sink := NewFakeEventSink(log)
	fence := ports.HostFence{HostID: "local", Generation: 1}
	ctx := context.Background()

	herdr.EnqueueScreen("p1", ports.HerdrPaneRead{Text: "busy"}, ports.HerdrPaneRead{Text: "idle"})
	r1, err := herdr.PaneRead(ctx, fence, "s1", "p1", ports.PaneReadRecentUnwrapped, 50)
	if err != nil || r1.Text != "busy" {
		t.Fatalf("r1=%+v err=%v", r1, err)
	}
	r2, err := herdr.PaneRead(ctx, fence, "s1", "p1", ports.PaneReadRecentUnwrapped, 50)
	if err != nil || r2.Text != "idle" {
		t.Fatalf("r2=%+v err=%v", r2, err)
	}
	if err := herdr.AgentPrompt(ctx, fence, "s1", "bot-a", "hi"); err != nil {
		t.Fatalf("AgentPrompt: %v", err)
	}
	if _, err := sink.Emit(ctx, ports.EventEnvelope{Kind: "turn_updated", PayloadJSON: `{}`}); err != nil {
		t.Fatalf("Emit: %v", err)
	}

	sub := NewFakeHerdrSubscription(4)
	herdr.SetSubscription(sub)
	gotSub, err := herdr.Subscribe(ctx, fence, "s1", nil)
	if err != nil {
		t.Fatalf("Subscribe: %v", err)
	}
	sub.Push(ports.HerdrEvent{Event: "agent_status", PaneID: "p1", Status: "working"})
	ev := <-gotSub.Events()
	if ev.Status != "working" {
		t.Fatalf("unexpected event: %+v", ev)
	}
	_ = gotSub.Close()

	entries := log.Snapshot()
	if len(entries) != 5 {
		t.Fatalf("expected 5 ordered calls, got %d", len(entries))
	}
	if entries[2].Method != "agent.prompt" || entries[3].Port != "event_sink" || entries[3].Seq <= entries[2].Seq {
		t.Fatalf("unexpected call ordering: %+v", entries)
	}
}

func TestLcErrorClassificationAndZeroValueFakes(t *testing.T) {
	c := ports.NewLcConflict("composer_busy", map[string]any{"retryable": true})
	if c.HTTPStatus() != http.StatusConflict || !c.IsRetryable() {
		t.Fatalf("unexpected conflict: status=%d retryable=%v", c.HTTPStatus(), c.IsRetryable())
	}
	u := ports.NewLcUncommitted("start_state_uncommitted", "r1", "msg", "err")
	if u.HTTPStatus() != http.StatusServiceUnavailable || !u.IsRetryable() {
		t.Fatalf("unexpected uncommitted: status=%d retryable=%v", u.HTTPStatus(), u.IsRetryable())
	}
	f := &ports.LcError{Kind: ports.LcForbidden, Body: map[string]any{"error": "forbidden"}}
	if f.HTTPStatus() != http.StatusForbidden || f.IsRetryable() {
		t.Fatalf("unexpected forbidden: status=%d retryable=%v", f.HTTPStatus(), f.IsRetryable())
	}
	unp := &ports.LcError{Kind: ports.LcUnprocessable, Body: map[string]any{"error": "too_long"}}
	if unp.HTTPStatus() != http.StatusUnprocessableEntity || unp.IsRetryable() {
		t.Fatalf("unexpected unprocessable: status=%d retryable=%v", unp.HTTPStatus(), unp.IsRetryable())
	}

	var zeroSM FakeSystemMessageWriter
	key := "k1"
	if err := zeroSM.AppendSystemMessageIdempotent(context.Background(), "b1", "hi", &key); err != nil {
		t.Fatalf("zero-value AppendSystemMessageIdempotent: %v", err)
	}
	if err := zeroSM.AppendSystemMessageIdempotent(context.Background(), "b1", "hi", &key); err != nil {
		t.Fatalf("duplicate AppendSystemMessageIdempotent: %v", err)
	}
	if len(zeroSM.MessagesSnapshot()) != 1 {
		t.Fatalf("expected 1 message, got %d", len(zeroSM.MessagesSnapshot()))
	}
}
