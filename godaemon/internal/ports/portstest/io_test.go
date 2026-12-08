package portstest

import (
	"context"
	"errors"
	"net/http"
	"sync"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

var (
	_ ports.Clock               = (*FakeClock)(nil)
	_ ports.DBContext           = (*FakeDBContext)(nil)
	_ ports.BotLock             = (*FakeBotLock)(nil)
	_ ports.ConfigReader        = (*FakeConfigReader)(nil)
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

func TestClockDeterministicDeadlinesResetDrainAndPeriodicLoop(t *testing.T) {
	clk := NewFakeClock(10_000)
	start := clk.MonoNow()
	t2 := clk.NewTimer(2 * time.Second)
	t1 := clk.NewTimer(1 * time.Second)

	clk.Advance(5 * time.Second)
	got1 := <-t1.C()
	got2 := <-t2.C()
	if got1.UnixMilli() != 11_000 || got2.UnixMilli() != 12_000 {
		t.Fatalf("deadlines mismatch: got1=%d got2=%d", got1.UnixMilli(), got2.UnixMilli())
	}
	if clk.Since(start) != 5*time.Second {
		t.Fatalf("Since=%v want 5s", clk.Since(start))
	}

	stale := clk.NewTimer(1 * time.Second)
	clk.Advance(1 * time.Second)
	stale.Reset(3 * time.Second)
	select {
	case v := <-stale.C():
		t.Fatalf("Reset must drain stale value, got %v", v)
	default:
	}
	clk.Advance(2 * time.Second)
	select {
	case v := <-stale.C():
		t.Fatalf("reset timer fired too early: %v", v)
	default:
	}
	clk.Advance(1 * time.Second)
	select {
	case v := <-stale.C():
		if v.UnixMilli() != 19_000 {
			t.Fatalf("reset timer fired at %d, want 19000", v.UnixMilli())
		}
	default:
		t.Fatal("reset timer did not fire")
	}

	clk2 := NewFakeClock(0)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var ticks []int64
	var mu sync.Mutex
	done := make(chan struct{})
	go func() {
		defer close(done)
		tm := clk2.NewTimer(1 * time.Second)
		defer tm.Stop()
		for {
			select {
			case ts := <-tm.C():
				mu.Lock()
				ticks = append(ticks, ts.UnixMilli())
				mu.Unlock()
				tm.Reset(1 * time.Second)
			case <-ctx.Done():
				return
			}
		}
	}()
	clk2.BlockUntilWaiters(1)
	clk2.AdvanceWithWaiters(10*time.Second, 1)
	cancel()
	<-done
	mu.Lock()
	if len(ticks) != 10 {
		t.Fatalf("expected 10 periodic ticks, got %d: %v", len(ticks), ticks)
	}
	for i, ts := range ticks {
		want := int64((i + 1) * 1000)
		if ts != want {
			t.Fatalf("tick[%d]=%d want %d", i, ts, want)
		}
	}
	mu.Unlock()

	sleepDone := make(chan error, 1)
	go func() {
		sleepDone <- clk2.Sleep(context.Background(), 2*time.Second)
	}()
	clk2.BlockUntilWaiters(1)
	clk2.Advance(2 * time.Second)
	if err := <-sleepDone; err != nil {
		t.Fatalf("Sleep failed: %v", err)
	}

	cCtx, cCancel := context.WithCancel(context.Background())
	cCancel()
	if err := clk2.Sleep(cCtx, 10*time.Second); !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context.Canceled, got %v", err)
	}
}

func TestBotLockHonorsContextCancel(t *testing.T) {
	lock := NewFakeBotLock()
	g, err := lock.LockBot(context.Background(), "bot-1")
	if err != nil {
		t.Fatalf("first lock: %v", err)
	}
	if !g.Held() || g.BotID() != "bot-1" {
		t.Fatalf("unexpected guard state: held=%v bot=%q", g.Held(), g.BotID())
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err = lock.LockBot(ctx, "bot-1")
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context.Canceled, got %v", err)
	}
	if !errors.Is(err, &ports.PortError{Kind: ports.PortUnavailable}) {
		t.Fatalf("expected PortUnavailable, got %v", err)
	}
	g.Unlock()
	if g.Held() {
		t.Fatal("guard should not be held after Unlock")
	}
}

func TestHerdrQueueSubscribeAndConcurrentCallLogOrdering(t *testing.T) {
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
	if err := herdr.PaneSendKeys(ctx, fence, "s1", "p1", []string{"Enter"}); err != nil {
		t.Fatalf("PaneSendKeys: %v", err)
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

	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 20; j++ {
				log.Record("concurrent", "op", nil)
			}
		}()
	}
	wg.Wait()

	entries := log.Snapshot()
	for i := 1; i < len(entries); i++ {
		if entries[i].Seq != entries[i-1].Seq+1 {
			t.Fatalf("CallLog out of order at %d: %d vs %d", i, entries[i-1].Seq, entries[i].Seq)
		}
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

func TestFakeBotLockConformance(t *testing.T) {
	RunBotLockConformance(t, func() ports.BotLock { return NewFakeBotLock() })
}

func TestFakeConfigReaderIdentityCarriesKindAndArgs(t *testing.T) {
	ctx := context.Background()
	cfg := NewFakeConfigReader(ports.ConfigSnapshot{Identities: []ports.IdentityInfo{
		{Name: "cc1", Host: "local", Kind: "claude", Args: []string{"--model", "x"}},
	}})
	id, err := cfg.Identity(ctx, "local", "cc1")
	if err != nil || id == nil {
		t.Fatalf("Identity: id=%v err=%v", id, err)
	}
	if id.Kind != "claude" || len(id.Args) != 2 || id.Args[1] != "x" {
		t.Fatalf("identity = %+v", id)
	}
}
