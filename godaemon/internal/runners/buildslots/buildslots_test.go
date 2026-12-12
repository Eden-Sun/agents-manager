package buildslots

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports/portstest"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/testdb"
)

func TestSweepReapsDeadHeldAndStaleWaitingButLeavesLiveWaiters(t *testing.T) {
	ctx := context.Background()
	store, _ := testdb.ShadowStore(t, "")
	now := db.Now()
	exec := func(stmt string, args ...any) {
		t.Helper()
		if err := store.Write(ctx, func(q db.CoreConn) error {
			_, err := q.ExecContext(ctx, stmt, args...)
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}
	insert := "INSERT INTO build_slots (holder, token, bot_id, purpose, host, status, since, last_seen, expires_at) VALUES (?, ?, NULL, 'test', 'local', ?, ?, ?, ?)"
	exec(insert, "holder", "tok", "held", "2026-01-01T00:00:00.001Z", now, db.IsoIn(300))
	exec(insert, "dead-waiter", "", "waiting", "2026-01-01T00:00:00.002Z", now, nil)
	exec(insert, "live-waiter", "", "waiting", "2026-01-01T00:00:00.003Z", now, nil)
	exec("UPDATE build_slots SET expires_at = '2020-01-01T00:00:00.000Z' WHERE holder = 'holder'")
	exec("UPDATE build_slots SET last_seen = '2020-01-01T00:00:00.000Z' WHERE holder = 'dead-waiter'")
	held, waiting := Sweep(ctx, store, &sync.Mutex{})
	if held != 1 || waiting != 1 {
		t.Fatalf("(held, waiting) = (%d, %d)", held, waiting)
	}
	var holders []string
	if err := store.Read(func(q db.CoreConn) error {
		rows, err := q.QueryContext(ctx, "SELECT holder FROM build_slots ORDER BY since")
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var h string
			if err := rows.Scan(&h); err != nil {
				return err
			}
			holders = append(holders, h)
		}
		return rows.Err()
	}); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(holders, []string{"live-waiter"}) {
		t.Fatalf("holder 過期收掉、dead-waiter 太久沒 poll 收掉，live-waiter 還在排隊沒被誤收: %v", holders)
	}
}

func TestSweepHoldsTheSlotLock(t *testing.T) {
	store, _ := testdb.ShadowStore(t, "")
	lock := &sync.Mutex{}
	lock.Lock()
	done := make(chan struct{})
	go func() {
		Sweep(context.Background(), store, lock)
		close(done)
	}()
	select {
	case <-done:
		t.Fatal("sweep must wait for the build slot lock")
	case <-time.After(50 * time.Millisecond):
	}
	lock.Unlock()
	<-done
}

func TestTheSweeperWaitsThirtySecondsAndStopsAtShutdown(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	store, _ := testdb.ShadowStore(t, "")
	if err := store.Write(ctx, func(q db.CoreConn) error {
		_, err := q.ExecContext(ctx, "INSERT INTO build_slots (holder, token, host, status, since, last_seen, expires_at) VALUES ('h','tok','local','held','t','t','2020-01-01T00:00:00.000Z')")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	clock := portstest.NewFakeClock(1791115200000)
	count := func() (n int) {
		_ = store.Read(func(q db.CoreConn) error {
			rows, err := q.QueryContext(ctx, "SELECT COUNT(*) FROM build_slots")
			if err != nil {
				return err
			}
			defer rows.Close()
			rows.Next()
			return rows.Scan(&n)
		})
		return n
	}
	done := make(chan struct{})
	go func() {
		NewSweeper(clock, store, &sync.Mutex{}).Run(ctx)
		close(done)
	}()
	clock.BlockUntilWaiters(1)
	clock.Advance(SweepEvery - time.Millisecond)
	clock.BlockUntilWaiters(1)
	if count() != 1 {
		t.Fatal("nothing reaped before the first 30 seconds")
	}
	clock.AdvanceWithWaiters(time.Millisecond, 1)
	if count() != 0 {
		t.Fatal("the first sweep runs after 30 seconds")
	}
	cancel()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("關機時迴圈要在 2 秒內離開，不是等睡完")
	}
}

func decode(t *testing.T, s string) map[string]any {
	t.Helper()
	var v map[string]any
	if err := json.Unmarshal([]byte(s), &v); err != nil {
		t.Fatal(err)
	}
	return v
}

func TestDigestIgnoresLeaseRenewals(t *testing.T) {
	a := decode(t, `{"total_active":1,"total_waiting":0,"slots":[{"holder":"h","status":"held","expires_at":"1"}],"remote":{"hosts":[]},"remote_runs":[]}`)
	b := decode(t, `{"total_active":1,"total_waiting":0,"slots":[{"holder":"h","status":"held","expires_at":"2"}],"remote":{"hosts":[]},"remote_runs":[]}`)
	if !equalDigest(a, b) {
		t.Fatal("a lease renewal does not change the digest")
	}
	b["total_active"] = float64(2)
	if equalDigest(a, b) {
		t.Fatal("a count change does")
	}
}

func equalDigest(a, b map[string]any) bool {
	x, _ := json.Marshal(digest(a))
	y, _ := json.Marshal(digest(b))
	return string(x) == string(y)
}

func TestDigestShapeMatchesRust(t *testing.T) {
	v := decode(t, `{"total_active":3,"total_waiting":1,"slots":[{"holder":"h","status":"held"}],"remote":{"hosts":[{"target":"me@a","active":2,"waiting":null,"x":1}]},"remote_runs":[{"call_id":"c","target":"me@a","pid":9}]}`)
	got, _ := json.Marshal(digest(v))
	if string(got) != `[3,1,[["h","held"]],[["me@a",2,null]],[["c","me@a"]]]` {
		t.Fatalf("digest = %s", got)
	}
	got, _ = json.Marshal(digest(map[string]any{}))
	if string(got) != `[null,null,[],[],[]]` {
		t.Fatalf("empty digest = %s", got)
	}
}

type events struct {
	mu   sync.Mutex
	sent []map[string]any
	err  error
}

func (e *events) Emit(_ context.Context, kind string, payload any) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	if kind != Event {
		panic(kind)
	}
	e.sent = append(e.sent, payload.(map[string]any))
	return e.err
}

func TestThePushOnlyEmitsWhenSomeoneListensAndTheDigestChanges(t *testing.T) {
	ctx := context.Background()
	listeners, snaps := 0, 0
	snap := `{"total_active":1,"total_waiting":0,"slots":[{"holder":"h","status":"held","expires_at":"1"}],"remote":{"hosts":[]},"remote_runs":[]}`
	var snapErr error
	ev := &events{}
	p := NewPusher(portstest.NewFakeClock(0), func() int { return listeners }, func(context.Context) (map[string]any, error) {
		snaps++
		return decode(t, snap), snapErr
	}, ev)
	p.Tick(ctx)
	if snaps != 0 || len(ev.sent) != 0 {
		t.Fatal("no listeners: no snapshot, no event")
	}
	listeners = 1
	p.Tick(ctx)
	if len(ev.sent) != 1 || ev.sent[0]["total_active"] != float64(1) {
		t.Fatalf("the first snapshot is pushed whole: %v", ev.sent)
	}
	snap = strings.Replace(snap, `"expires_at":"1"`, `"expires_at":"2"`, 1)
	p.Tick(ctx)
	if len(ev.sent) != 1 {
		t.Fatal("a lease renewal is not pushed")
	}
	snapErr = errors.New("db down")
	snap = strings.Replace(snap, `"total_active":1`, `"total_active":2`, 1)
	p.Tick(ctx)
	if len(ev.sent) != 1 {
		t.Fatal("a failed snapshot is skipped")
	}
	snapErr = nil
	ev.err = errors.New("bus closed")
	p.Tick(ctx)
	if len(ev.sent) != 2 {
		t.Fatal("a changed digest is pushed")
	}
	ev.err = nil
	p.Tick(ctx)
	if len(ev.sent) != 2 {
		t.Fatal("the digest is remembered even when the emit failed")
	}
}

func TestThePushWaitsFiveSecondsAndStopsAtShutdown(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	clock := portstest.NewFakeClock(0)
	ev := &events{}
	var mu sync.Mutex
	ticks := 0
	p := NewPusher(clock, func() int { return 1 }, func(context.Context) (map[string]any, error) {
		mu.Lock()
		defer mu.Unlock()
		ticks++
		return map[string]any{"total_active": float64(ticks)}, nil
	}, ev)
	done := make(chan struct{})
	go func() {
		p.Run(ctx)
		close(done)
	}()
	clock.BlockUntilWaiters(1)
	clock.Advance(PushEvery - time.Millisecond)
	clock.BlockUntilWaiters(1)
	mu.Lock()
	early := ticks
	mu.Unlock()
	if early != 0 {
		t.Fatal("nothing before the first five seconds")
	}
	clock.AdvanceWithWaiters(time.Millisecond, 1)
	clock.AdvanceWithWaiters(PushEvery, 1)
	cancel()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("the push loop must leave on shutdown")
	}
	if len(ev.sent) != 2 {
		t.Fatalf("one push every five seconds: %d", len(ev.sent))
	}
}

func TestSQLAndTimingAreVerbatim(t *testing.T) {
	base := read(t, "../../../../crates/am-base/src/build_scheduler.rs")
	for _, lit := range []string{
		`sqlx::query("` + sqlReapExpiredHeld + `")`,
		`sqlx::query("` + sqlReapStaleWaiting + `")`,
		`const STALE_WAITING: Duration = Duration::from_secs(60);`,
		`pub const SWEEP_EVERY: Duration = Duration::from_secs(30);`,
		`let _g = app.build_slot_lock().lock().await;
    let now = now_str();
    let held = reap_expired_held(app.db(), &now).await.unwrap_or(0);
    let waiting = reap_stale_waiting(app.db()).await.unwrap_or(0);`,
	} {
		if !strings.Contains(base, lit) {
			t.Errorf("build_scheduler.rs drifted: %s", lit)
		}
	}
	sched := read(t, "../../../../daemon/src/runners/build_scheduler.rs")
	if !strings.Contains(sched, `crate::background_loop::spawn_periodic(&app, "build scheduler sweeper", TICK_EVERY, TICK_EVERY, |app| async move {`) {
		t.Error("runners/build_scheduler.rs spawn drifted")
	}
	counts := read(t, "../../../../daemon/src/runners/build_counts.rs")
	for _, lit := range []string{
		`const PUSH_EVERY: Duration = Duration::from_secs(5);`,
		`pub const EVENT: &str = "` + Event + `";`,
		`crate::background_loop::spawn_periodic(&app, "build slots push", PUSH_EVERY, PUSH_EVERY, move |app| {`,
		`if app.ws_listeners() == 0 {
                return;
            }
            let Ok(v) = snapshot(&app).await else { return };
            let d = digest(&v);
            let mut last = last.lock().await;
            if last.as_ref() != Some(&d) {
                *last = Some(d);
                app.emit(EVENT, v).await;
            }`,
		`.map(|a| a.iter().map(|s| json!([s["holder"], s["status"]])).collect())`,
		`.map(|a| a.iter().map(|h| json!([h["target"], h["active"], h["waiting"]])).collect())`,
		`.map(|a| a.iter().map(|r| json!([r["call_id"], r["target"]])).collect())`,
		`json!([v["total_active"], v["total_waiting"], slots, hosts, runs])`,
	} {
		if !strings.Contains(counts, lit) {
			t.Errorf("build_counts.rs drifted: %s", lit)
		}
	}
}

func read(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}
