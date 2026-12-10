package webpush

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/eventbus"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisorinbox"
)

type namedTasks struct {
	mu    sync.Mutex
	names []string
	wg    sync.WaitGroup
}

func (n *namedTasks) PortMode() ports.Mode { return ports.ModeReplay }
func (n *namedTasks) Go(ctx context.Context, name string, fn func(context.Context)) {
	n.mu.Lock()
	n.names = append(n.names, name)
	n.mu.Unlock()
	n.wg.Add(1)
	go func() { defer n.wg.Done(); fn(ctx) }()
}
func (n *namedTasks) Wait() { n.wg.Wait() }
func (n *namedTasks) got() []string {
	n.mu.Lock()
	defer n.mu.Unlock()
	return append([]string(nil), n.names...)
}

func TestEventsAreDecodedIntoMapsAndANonObjectPayloadIsAnEmptyMap(t *testing.T) {
	bus := eventbus.NewBus()
	rx := bus.Subscribe()
	_ = bus.Emit(context.Background(), "turn_updated", map[string]any{"bot_id": "b1", "turn": map[string]any{"id": "t1"}})
	_ = bus.Emit(context.Background(), "odd", []int{1})
	a, _ := rx.Recv(context.Background())
	b, _ := rx.Recv(context.Background())
	ea, eb := toEvent(a), toEvent(b)
	if ea.Kind != "turn_updated" || ea.Data["bot_id"] != "b1" || ea.Data["turn"].(map[string]any)["id"] != "t1" {
		t.Fatal(ea)
	}
	if eb.Data == nil || len(eb.Data) != 0 {
		t.Fatal(eb)
	}
}

func TestTheMainLoopSubscribesWhenBuiltSpawnsTurnEventsAndStopsOnCancel(t *testing.T) {
	tasks := &namedTasks{}
	s, _, _, _ := newTestService(t, func(d *Deps) { d.Tasks = tasks })
	bus := eventbus.NewBus()
	l := NewMainLoop(s, bus)
	_ = bus.Emit(context.Background(), "turn_updated", map[string]any{"bot_id": "b1", "turn": map[string]any{"id": "t1", "status": "running"}})
	_ = bus.Emit(context.Background(), "bot_updated", map[string]any{"bot": map[string]any{}})
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { l.Run(ctx); close(done) }()
	deadline := time.Now().Add(5 * time.Second)
	for len(tasks.got()) == 0 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if got := tasks.got(); len(got) != 1 || got[0] != "webpush-turn" {
		t.Fatal("啟動前發的 turn_updated 也收得到，且各自 spawn；其他事件就地處理", got)
	}
	cancel()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("關機要能取消並 join")
	}
	tasks.Wait()
}

func TestTheIncidentLoopStopsOnCancel(t *testing.T) {
	s, _, _, _ := newTestService(t)
	bus := eventbus.NewBus()
	l := NewIncidentLoop(s, bus)
	_ = bus.Emit(context.Background(), "supervisor_changed", map[string]any{"incident": map[string]any{"id": "i1"}})
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { l.Run(ctx); close(done) }()
	cancel()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("join")
	}
	if IncidentLoopName != "webpush-incident" || MainLoopName != "webpush-main" || NewModelsLoopName != "webpush-new-models" || ResetCreditLoopName != "webpush-reset-credits" {
		t.Fatal("W0 knownLoops")
	}
}

type countSnap struct{ n atomic.Int32 }

func (c *countSnap) SnapshotWithHeldBots(context.Context) map[string]any {
	c.n.Add(1)
	return map[string]any{}
}

type countScan struct{ n atomic.Int32 }

func (c *countScan) Run(context.Context) { c.n.Add(1) }

func TestWireExtraNotifiersSetsTheInboxObserverOnce(t *testing.T) {
	s, _, _, _ := newTestService(t)
	var observer supervisorinbox.InboxObserver
	WireExtraNotifiers(context.Background(), s, "sha1", func(o supervisorinbox.InboxObserver) { observer = o })
	if observer == nil {
		t.Fatal("wire 時掛上 inbox observer")
	}
	WireExtraNotifiers(context.Background(), s, "sha1", nil)
}

func runLoop(t *testing.T, run func(context.Context)) func() {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { run(ctx); close(done) }()
	return func() {
		cancel()
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Fatal("ctx 取消後要結束")
		}
	}
}

func TestTheResetCreditLoopTicksAt30sThenEvery60s(t *testing.T) {
	s, _, clock, _ := newTestService(t)
	snap := &countSnap{}
	stop := runLoop(t, (&ResetCreditLoop{Svc: s, Snapshot: snap}).Run)
	clock.BlockUntilWaiters(1)
	clock.AdvanceWithWaiters(29*time.Second, 1)
	if snap.n.Load() != 0 {
		t.Fatal("重置券第一拍 30 秒")
	}
	clock.AdvanceWithWaiters(time.Second, 1)
	clock.AdvanceWithWaiters(60*time.Second, 1)
	if snap.n.Load() != 2 {
		t.Fatal("之後每 60 秒", snap.n.Load())
	}
	stop()
}

func TestTheNewModelsLoopTicksAt120sThenEvery6h(t *testing.T) {
	s, _, clock, _ := newTestService(t)
	scan := &countScan{}
	stop := runLoop(t, (&NewModelsLoop{Svc: s, Scan: scan}).Run)
	clock.BlockUntilWaiters(1)
	clock.AdvanceWithWaiters(119*time.Second, 1)
	if scan.n.Load() != 0 {
		t.Fatal("新模型掃描第一拍 120 秒")
	}
	clock.AdvanceWithWaiters(time.Second, 1)
	clock.AdvanceWithWaiters(6*time.Hour-time.Second, 1)
	if scan.n.Load() != 1 {
		t.Fatal("之後每 6 小時", scan.n.Load())
	}
	clock.AdvanceWithWaiters(time.Second, 1)
	if scan.n.Load() != 2 {
		t.Fatal("6 小時到", scan.n.Load())
	}
	stop()
}
