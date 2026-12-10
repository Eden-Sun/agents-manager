package lcaux

import (
	"context"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports/portstest"
)

type turnDelivery struct {
	store *db.CoreStore
	mu    sync.Mutex
	n     int
}

func (d *turnDelivery) PromptRelayedQueueable(ctx context.Context, botID, text, crid string, _ *string, _ string) (ports.PromptOut, error) {
	d.mu.Lock()
	d.n++
	id := fmt.Sprintf("t-alert-%d", d.n)
	d.mu.Unlock()
	now := time.Now().UTC().Format("2006-01-02T15:04:05.000Z")
	err := d.store.Write(ctx, func(q db.CoreConn) error {
		conv := "conv-" + botID
		if _, err := q.ExecContext(ctx, `INSERT INTO turns (id, conversation_id, origin, status, delivery, client_request_id, prompt_text, created_at) VALUES (?, ?, 'external', 'queued', 'pending', ?, ?, ?)`, id, conv, crid, text, now); err != nil {
			return err
		}
		_, err := q.ExecContext(ctx, `INSERT INTO messages (id, conversation_id, turn_id, role, content, source, created_at) VALUES (?, ?, ?, 'user', ?, 'web', ?)`, "m-"+id, conv, id, text, now)
		return err
	})
	return ports.PromptOut{TurnID: id, Delivery: "queued"}, err
}

func alertsIn(t *testing.T, store *db.CoreStore, conv string) int {
	t.Helper()
	var n int
	if err := store.Read(func(q db.CoreConn) error {
		rows, err := q.QueryContext(context.Background(), `SELECT COUNT(*) FROM messages WHERE conversation_id=? AND role='user' AND content LIKE ?`, conv, AlertMark+"%")
		if err != nil {
			return err
		}
		defer rows.Close()
		rows.Next()
		return rows.Scan(&n)
	}); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestThePeriodicSweepTellsTheParentAboutAChildWhoseBlockedEdgeWasMissed(t *testing.T) {
	ctx := context.Background()
	store := openTestCoreStore(t, "")
	conv := seedProjectBotConv(t, store, "p1", "/tmp/p1", "parent", "p-sweep", "claude", "user", nil, nil)
	seedProjectBotConv(t, store, "p1", "/tmp/p1", "kid", "kid-sweep", "claude", "child", strPtr("parent"), nil)
	if err := store.Write(ctx, func(q db.CoreConn) error {
		pr := db.NewRun("r-parent", "parent", "running", "2026-10-02T09:00:00.000Z")
		pr.PaneID = strPtr("pane-parent")
		if err := db.Insert(ctx, q, &pr); err != nil {
			return err
		}
		cr := db.NewRun("r-kid", "kid", "running", "2026-10-02T09:00:00.000Z")
		cr.PaneID = strPtr("pane-kid")
		if err := db.Insert(ctx, q, &cr); err != nil {
			return err
		}
		_, err := q.ExecContext(ctx, `UPDATE runs SET agent_status='blocked' WHERE bot_id=?`, "kid")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	herdrPort := portstest.NewFakeHerdrPort(nil)
	herdrPort.SetScreen("pane-kid", "Do you want to proceed?\n❯ 1. Yes\n  2. No")
	hostRun := portstest.NewFakeHostRuntime(nil)
	hostRun.SetFence("local", ports.HostFence{HostID: "local", Generation: 1})
	hostRun.SetRunSession("r-kid", "am")
	state := NewAlertState()
	deps := AlertDeps{
		Store:    store,
		State:    state,
		Clock:    portstest.NewFakeClock(time.Now().UnixMilli()),
		Herdr:    herdrPort,
		HostRun:  hostRun,
		Delivery: &turnDelivery{store: store},
	}
	sweep := func() int { return SweepChildAlerts(ctx, deps, AlertRetry[:], nil) }

	release := state.StartWorking("kid")
	if got := sweep(); got != 0 {
		t.Fatalf("那一條邊的通知工作還在跑（等 8 秒、或在重試之間）：不再開一個，got %d", got)
	}
	release()

	if got := sweep(); got != 1 {
		t.Fatalf("got %d", got)
	}
	if state.IsWorking("kid") {
		t.Fatal("同步跑完要放掉認領，否則這個 run 之後的提醒都被擋掉")
	}
	if got := alertsIn(t, store, conv); got != 1 {
		t.Fatalf("DB 恢復、對帳寫成 blocked 之後，parent 最終收到一次，got %d", got)
	}
	sweep()
	if got := alertsIn(t, store, conv); got != 1 {
		t.Fatalf("同一次 blocked 再掃不重送，got %d", got)
	}

	if err := store.Write(ctx, func(q db.CoreConn) error {
		_, err := q.ExecContext(ctx, `UPDATE runs SET agent_status='idle' WHERE bot_id=?`, "kid")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	state.Forget("kid")
	if got := sweep(); got != 0 {
		t.Fatalf("已經不 blocked 的不補，got %d", got)
	}
	if got := alertsIn(t, store, conv); got != 1 {
		t.Fatalf("不補送舊問題，got %d", got)
	}
}

func TestTheSweepSpawnsOneWorkerPerBlockedChildAndHoldsItsWorkingMark(t *testing.T) {
	ctx := context.Background()
	store := openTestCoreStore(t, "")
	seedProjectBotConv(t, store, "p1", "/tmp/p1", "parent", "p", "claude", "user", nil, nil)
	seedProjectBotConv(t, store, "p1", "/tmp/p1", "kid", "kid", "claude", "child", strPtr("parent"), nil)
	seedProjectBotConv(t, store, "p1", "/tmp/p1", "own", "own", "claude", "user", nil, nil)
	if err := store.Write(ctx, func(q db.CoreConn) error {
		for _, id := range []string{"kid", "own"} {
			r := db.NewRun("r-"+id, id, "running", "2026-10-02T09:00:00.000Z")
			r.AgentStatus = "blocked"
			if err := db.Insert(ctx, q, &r); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	state := NewAlertState()
	deps := AlertDeps{Store: store, State: state, Clock: portstest.NewFakeClock(0)}
	var jobs []func()
	if got := SweepChildAlerts(ctx, deps, AlertRetry[:], func(f func()) { jobs = append(jobs, f) }); got != 1 || len(jobs) != 1 {
		t.Fatalf("only a managed child with a parent counts: %d %d", got, len(jobs))
	}
	if !state.IsWorking("kid") || SweepChildAlerts(ctx, deps, AlertRetry[:], func(f func()) { jobs = append(jobs, f) }) != 0 {
		t.Fatal("the spawned worker holds the working mark until it ends")
	}
	jobs[0]()
	if state.IsWorking("kid") {
		t.Fatal("the mark is released when the worker ends")
	}
}

type unreadableHerdr struct{ ports.HerdrPort }

func (unreadableHerdr) PaneRead(context.Context, ports.HostFence, ports.SessionID, string, ports.PaneReadSource, uint32) (ports.HerdrPaneRead, error) {
	return ports.HerdrPaneRead{}, fmt.Errorf("pane.read refused")
}

type sleepLog struct {
	*portstest.FakeClock
	mu    sync.Mutex
	slept []time.Duration
}

func (c *sleepLog) Sleep(_ context.Context, d time.Duration) error {
	c.mu.Lock()
	c.slept = append(c.slept, d)
	c.mu.Unlock()
	return nil
}

func TestTheSpawnedWorkerRetriesOnTheGivenSchedule(t *testing.T) {
	ctx := context.Background()
	store := openTestCoreStore(t, "")
	seedProjectBotConv(t, store, "p1", "/tmp/p1", "parent", "p", "claude", "user", nil, nil)
	seedProjectBotConv(t, store, "p1", "/tmp/p1", "kid", "kid", "claude", "child", strPtr("parent"), nil)
	if err := store.Write(ctx, func(q db.CoreConn) error {
		pr := db.NewRun("r-parent", "parent", "running", "2026-10-02T09:00:00.000Z")
		pr.PaneID = strPtr("pane-parent")
		if err := db.Insert(ctx, q, &pr); err != nil {
			return err
		}
		r := db.NewRun("r-kid", "kid", "running", "2026-10-02T09:00:00.000Z")
		r.PaneID = strPtr("pane-kid")
		r.AgentStatus = "blocked"
		return db.Insert(ctx, q, &r)
	}); err != nil {
		t.Fatal(err)
	}
	hostRun := portstest.NewFakeHostRuntime(nil)
	hostRun.SetFence("local", ports.HostFence{HostID: "local", Generation: 1})
	hostRun.SetRunSession("r-kid", "am")
	clock := &sleepLog{FakeClock: portstest.NewFakeClock(0)}
	deps := AlertDeps{Store: store, State: NewAlertState(), Clock: clock, Herdr: unreadableHerdr{portstest.NewFakeHerdrPort(nil)}, HostRun: hostRun}
	retry := []time.Duration{3 * time.Second, 7 * time.Second}
	if got := SweepChildAlerts(ctx, deps, retry, func(f func()) { f() }); got != 1 {
		t.Fatalf("got %d", got)
	}
	if len(clock.slept) != 2 || clock.slept[0] != retry[0] || clock.slept[1] != retry[1] {
		t.Fatalf("the spawned worker keeps telling on the sweep's retry schedule: %v", clock.slept)
	}
}
