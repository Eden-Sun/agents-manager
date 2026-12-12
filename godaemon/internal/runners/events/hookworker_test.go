package events

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/appstate"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/hookinbox"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/hookrecv"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports/portstest"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/testdb"
)

const testNow = "2026-09-01T00:00:00.000Z"

type arrivals struct {
	t    *testing.T
	ch   chan string
	seen map[string]bool
}

func newArrivals(t *testing.T) *arrivals {
	return &arrivals{t: t, ch: make(chan string, 4096), seen: map[string]bool{}}
}

func (a *arrivals) next() string {
	a.t.Helper()
	select {
	case got := <-a.ch:
		a.seen[got] = true
		return got
	case <-time.After(30 * time.Second):
		a.t.Fatal("timed out waiting for an arrival")
		return ""
	}
}

func (a *arrivals) await(id string) {
	a.t.Helper()
	for !a.seen[id] {
		a.next()
	}
}

func (a *arrivals) count(n int) {
	a.t.Helper()
	for range n {
		a.next()
	}
}

type fakeProc struct {
	locks        ports.BotLock
	claimStarted *arrivals
	started      *arrivals
	claimOnce    sync.Once
	claimGate    chan struct{}
	stopGates    map[string]chan struct{}
	preLockGates map[string]chan struct{}
	failOnce     map[string]bool
}

func (p *fakeProc) openClaims() { p.claimOnce.Do(func() { close(p.claimGate) }) }

func (p *fakeProc) ProcessFor(ctx context.Context, body hookrecv.HookBody, eventID *string) error {
	id := *eventID
	if hookrecv.IsClaimCollision(body) {
		p.claimStarted.ch <- id
		select {
		case <-p.claimGate:
		case <-ctx.Done():
			return ctx.Err()
		}
		if p.failOnce[id] {
			delete(p.failOnce, id)
			return errors.New("jev unreachable")
		}
		return nil
	}
	p.started.ch <- id
	if gate, ok := p.preLockGates[id]; ok {
		select {
		case <-gate:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	guard, err := p.locks.LockBot(ctx, ports.BotID(body.BotID))
	if err != nil {
		return err
	}
	defer guard.Unlock()
	if gate, ok := p.stopGates[id]; ok {
		select {
		case <-gate:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	return nil
}

type hookEnv struct {
	t      *testing.T
	raw    *sql.DB
	inbox  hookinbox.Inbox
	worker *Worker
	proc   *fakeProc
	locks  *appstate.BotLocks
	done   *arrivals
}

func newHookEnv(t *testing.T) *hookEnv {
	t.Helper()
	store, path := testdb.ShadowStore(t, "")
	raw, err := sql.Open("sqlite", "file:"+path+"?_pragma=busy_timeout(10000)")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { raw.Close() })
	locks := appstate.NewBotLocks()
	inbox := hookinbox.Inbox{DB: store, Clock: portstest.NewFakeClock(1_790_000_000_000)}
	proc := &fakeProc{
		locks:        locks,
		claimStarted: newArrivals(t),
		started:      newArrivals(t),
		claimGate:    make(chan struct{}),
		stopGates:    map[string]chan struct{}{},
		failOnce:     map[string]bool{},
	}
	w := NewWorker(inbox, proc)
	w.now = func() string { return testNow }
	e := &hookEnv{t: t, raw: raw, inbox: inbox, worker: w, proc: proc, locks: locks, done: newArrivals(t)}
	w.onDone = func(id string) { e.done.ch <- id }
	t.Cleanup(proc.openClaims)
	return e
}

func (e *hookEnv) accept(body hookrecv.HookBody) {
	e.t.Helper()
	if got, err := e.inbox.Accept(context.Background(), body, hookinbox.SourceHTTP); err != nil || got != hookinbox.Stored {
		e.t.Fatalf("accept = %v, %v; want stored", got, err)
	}
}

func (e *hookEnv) ids(bot string) []string {
	e.t.Helper()
	rows, err := e.raw.Query("SELECT id FROM hook_events WHERE bot_id=? ORDER BY rowid", bot)
	if err != nil {
		e.t.Fatal(err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			e.t.Fatal(err)
		}
		out = append(out, id)
	}
	if err := rows.Err(); err != nil {
		e.t.Fatal(err)
	}
	return out
}

func (e *hookEnv) processed(id string) bool {
	e.t.Helper()
	var at sql.NullString
	if err := e.raw.QueryRow("SELECT processed_at FROM hook_events WHERE id=?", id).Scan(&at); err != nil {
		e.t.Fatal(err)
	}
	return at.Valid
}

func (e *hookEnv) drainAsync() <-chan drainResult {
	ch := make(chan drainResult, 1)
	go func() {
		n, err := e.worker.DrainOnce(context.Background())
		ch <- drainResult{n, err}
	}()
	return ch
}

type drainResult struct {
	n   int
	err error
}

func (e *hookEnv) awaitDrain(ch <-chan drainResult) drainResult {
	e.t.Helper()
	select {
	case r := <-ch:
		return r
	case <-time.After(30 * time.Second):
		e.t.Fatal("drain did not finish")
		return drainResult{}
	}
}

func stopBody(bot, prompt string) hookrecv.HookBody {
	at := "2026-09-17T12:00:00.000Z-" + prompt
	return hookrecv.HookBody{
		BotID:      bot,
		Provider:   "claude",
		ReceivedAt: &at,
		Payload: map[string]any{
			"hook_event_name": "Stop", "session_id": "sess-1", "prompt_id": prompt, "last_assistant_message": "done",
		},
	}
}

func claimBody(bot, child string, issue int) hookrecv.HookBody {
	at := fmt.Sprintf("2026-10-13T00:00:00.000Z-%d", issue)
	return hookrecv.HookBody{
		BotID:      bot,
		Provider:   "claude",
		ReceivedAt: &at,
		Payload: map[string]any{
			"hook_event_name": hookrecv.ClaimCollisionEvent,
			"issue":           issue,
			"title":           fmt.Sprintf("修正遠端 claim 撞題提醒 %d", issue),
			"child":           child,
			"branch":          fmt.Sprintf("fix/pm%d", issue),
		},
	}
}

func TestClaimCheckStaysPendingUntilProcessedAndStopOfSameBotRuns(t *testing.T) {
	e := newHookEnv(t)
	e.accept(claimBody("caller", "caller", 1626))
	e.accept(stopBody("caller", "pa"))
	ids := e.ids("caller")
	claimID, stopID := ids[0], ids[1]

	preLock := make(chan struct{})
	e.proc.preLockGates = map[string]chan struct{}{stopID: preLock}
	ch := e.drainAsync()
	e.proc.claimStarted.await(claimID)
	e.proc.started.await(stopID)
	guard, ok := e.locks.TryLockBot("caller")
	if !ok {
		t.Fatal("a claim check must not hold the bot lock")
	}
	guard.Unlock()
	close(preLock)
	e.done.await(stopID)
	if e.processed(claimID) {
		t.Fatal("claim row must not be ACKed before its check finishes")
	}
	e.proc.openClaims()
	if r := e.awaitDrain(ch); r.err != nil || r.n != 2 {
		t.Fatalf("drain = %+v", r)
	}
	if !e.processed(claimID) {
		t.Fatal("claim row must be ACKed once its check finishes")
	}
}

func TestBotHoldingItsLockDoesNotDelayOtherBots(t *testing.T) {
	e := newHookEnv(t)
	e.accept(stopBody("a", "pa"))
	e.accept(stopBody("b", "pb"))
	aID, bID := e.ids("a")[0], e.ids("b")[0]

	held, err := e.locks.LockBot(context.Background(), "a")
	if err != nil {
		t.Fatal(err)
	}
	ch := e.drainAsync()
	e.done.await(bID)
	if e.processed(aID) {
		t.Fatal("a is still blocked on its lock")
	}
	select {
	case r := <-ch:
		t.Fatalf("drain finished while a holds its lock: %+v", r)
	default:
	}

	held.Unlock()
	if r := e.awaitDrain(ch); r.err != nil || r.n != 2 {
		t.Fatalf("drain = %+v", r)
	}
	if !e.processed(aID) {
		t.Fatal("a must be processed after its lock is released")
	}
}

func TestHookArrivingWhileAnotherBotIsStuckIsNotDelayed(t *testing.T) {
	e := newHookEnv(t)
	e.accept(stopBody("a", "pa"))
	aID := e.ids("a")[0]

	held, err := e.locks.LockBot(context.Background(), "a")
	if err != nil {
		t.Fatal(err)
	}
	ch := e.drainAsync()
	time.Sleep(50 * time.Millisecond)
	select {
	case <-ch:
		t.Fatal("drain must wait while a holds its lock")
	default:
	}

	e.accept(stopBody("b", "pb"))
	bID := e.ids("b")[0]
	e.worker.Wake()
	e.done.await(bID)
	if e.processed(aID) {
		t.Fatal("a is still blocked")
	}

	held.Unlock()
	if r := e.awaitDrain(ch); r.err != nil || r.n != 2 {
		t.Fatalf("drain = %+v", r)
	}
	if !e.processed(aID) {
		t.Fatal("a must be processed after its lock is released")
	}
}

func TestBacklogPastTheBatchLimitDoesNotHideOtherBots(t *testing.T) {
	e := newHookEnv(t)
	for i := range 2*hookBatch + 2 {
		e.accept(stopBody("a", fmt.Sprintf("pa%d", i)))
	}
	aID := e.ids("a")[0]
	others := make([]string, 0, 7)
	for i := range 7 {
		bot := fmt.Sprintf("b%d", i)
		e.accept(stopBody(bot, fmt.Sprintf("pb%d", i)))
		others = append(others, e.ids(bot)[0])
	}

	held, err := e.locks.LockBot(context.Background(), "a")
	if err != nil {
		t.Fatal(err)
	}
	ch := e.drainAsync()
	for _, id := range others {
		e.done.await(id)
	}
	if e.processed(aID) {
		t.Fatal("a is still blocked")
	}

	held.Unlock()
	e.awaitDrain(ch)
	var left int
	if err := e.raw.QueryRow("SELECT COUNT(*) FROM hook_events WHERE processed_at IS NULL").Scan(&left); err != nil {
		t.Fatal(err)
	}
	if left != 0 {
		t.Fatalf("%d rows left unprocessed", left)
	}
}

func TestSlowClaimChecksDoNotTakeTheWorkersFromOtherBots(t *testing.T) {
	e := newHookEnv(t)
	claims := make([]string, 0, 8)
	for i := range 8 {
		bot := fmt.Sprintf("slow-%d", i)
		e.accept(claimBody(bot, bot, 1700+i))
		claims = append(claims, e.ids(bot)[0])
	}
	e.accept(stopBody("quiet", "pq"))
	quietStop := e.ids("quiet")[0]

	ch := e.drainAsync()
	e.proc.claimStarted.count(maxClaimChecks)
	e.worker.Wake()
	e.done.await(quietStop)
	if e.processed(claims[0]) {
		t.Fatal("claim must not be ACKed while its check is pending")
	}

	e.proc.openClaims()
	if r := e.awaitDrain(ch); r.err != nil {
		t.Fatalf("drain = %+v", r)
	}
	for _, id := range claims {
		if !e.processed(id) {
			t.Fatalf("claim %s must be ACKed after its check", id)
		}
	}
}

func TestClaimChecksAcrossManyBotsDoNotHideALaterBotsHooks(t *testing.T) {
	e := newHookEnv(t)
	claims := make([]string, 0, hookBatch+16)
	for i := range hookBatch + 16 {
		bot := fmt.Sprintf("starve-%d", i)
		e.accept(claimBody(bot, bot, 2000+i))
		claims = append(claims, e.ids(bot)[0])
	}
	e.accept(stopBody("quiet", "pq"))
	quietStop := e.ids("quiet")[0]

	ch := e.drainAsync()
	e.proc.claimStarted.count(1)
	e.worker.Wake()
	e.done.await(quietStop)

	e.proc.openClaims()
	e.awaitDrain(ch)
	for _, id := range claims {
		if !e.processed(id) {
			t.Fatalf("claim %s must be ACKed after its check", id)
		}
	}
}

func TestAFailedClaimCheckStaysPendingWithBackoff(t *testing.T) {
	e := newHookEnv(t)
	e.accept(claimBody("caller", "caller", 1800))
	id := e.ids("caller")[0]
	e.proc.failOnce[id] = true
	e.proc.openClaims()

	if r := e.awaitDrain(e.drainAsync()); r.err != nil || r.n != 0 {
		t.Fatalf("drain = %+v", r)
	}
	if e.processed(id) {
		t.Fatal("a failed claim check must not be ACKed")
	}
	var attempts int64
	if err := e.raw.QueryRow("SELECT attempts FROM hook_events WHERE id=?", id).Scan(&attempts); err != nil {
		t.Fatal(err)
	}
	if attempts != 1 {
		t.Fatalf("attempts = %d; want 1", attempts)
	}
}

func TestInFlightClaimIsNotDispatchedTwice(t *testing.T) {
	e := newHookEnv(t)
	e.accept(claimBody("caller", "caller", 1900))
	id := e.ids("caller")[0]
	if !e.worker.markInFlight(id) {
		t.Fatal("first mark must succeed")
	}
	if e.worker.markInFlight(id) {
		t.Fatal("a claim already in flight must not be marked twice")
	}
	e.worker.releaseInFlight(id)
	if !e.worker.markInFlight(id) {
		t.Fatal("a released claim must be markable again")
	}
}

func TestUnparseableBodyIsDroppedAndTheRestStillRun(t *testing.T) {
	e := newHookEnv(t)
	e.accept(stopBody("a", "pa"))
	if _, err := e.raw.Exec("UPDATE hook_events SET body_json='{not json' WHERE bot_id='a'"); err != nil {
		t.Fatal(err)
	}
	e.accept(stopBody("a", "pa2"))
	if r := e.awaitDrain(e.drainAsync()); r.err != nil || r.n != 1 {
		t.Fatalf("drain = %+v", r)
	}
	var reason sql.NullString
	if err := e.raw.QueryRow("SELECT last_error FROM hook_events WHERE bot_id='a' AND processed_at IS NOT NULL AND last_error IS NOT NULL").Scan(&reason); err != nil {
		t.Fatal(err)
	}
	if reason.String != hookinbox.UnparseableBodyReason {
		t.Fatalf("last_error = %q", reason.String)
	}
}

type panicOnce struct {
	HookStore
	fired chan struct{}
	once  sync.Once
}

func (p *panicOnce) Prune(ctx context.Context) error {
	first := false
	p.once.Do(func() { first = true })
	if first {
		close(p.fired)
		panic("test-injected hook inbox tick panic")
	}
	return p.HookStore.Prune(ctx)
}

func TestWorkerRestartsAfterAPanicAndKeepsDraining(t *testing.T) {
	e := newHookEnv(t)
	store := &panicOnce{HookStore: e.inbox, fired: make(chan struct{})}
	e.worker.store = store
	bg := appstate.NewBackground()
	bg.SpawnRestartable("hook inbox worker", e.worker.Run)
	t.Cleanup(bg.Stop)

	select {
	case <-store.fired:
	case <-time.After(30 * time.Second):
		t.Fatal("the injected panic never fired")
	}
	e.accept(stopBody("a", "pa"))
	e.worker.Wake()
	e.done.await(e.ids("a")[0])
}
