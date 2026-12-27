package schedules

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/agycopy"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/testdb"
)

type cloneCall struct{ host, identity, src, cwd string }

type seedCall struct {
	bot, text, crid string
	relayed         bool
	class           ports.QueueClass
}

type scriptedAgy struct {
	mu      sync.Mutex
	clones  []cloneCall
	onClone func() (string, error)
	sweeps  []string
	seeds   []seedCall
	onSeed  func(n int) (ports.PromptOut, error)
	binds   []string
	onBind  func() error
}

func text(s *string) string {
	if s == nil {
		return "<nil>"
	}
	return *s
}

func (a *scriptedAgy) CloneRegistered(_ context.Context, o agycopy.Owner, src string, cwd *string) (string, func(), error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.clones = append(a.clones, cloneCall{o.Host, text(o.Identity), src, text(cwd)})
	if a.onClone != nil {
		id, err := a.onClone()
		return id, func() {}, err
	}
	return "copy-of-" + src, func() {}, nil
}

func (a *scriptedAgy) SweepCopies(_ context.Context, bot *string) (int, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.sweeps = append(a.sweeps, text(bot))
	return 0, nil
}

func (a *scriptedAgy) PromptRelayedQueueable(_ context.Context, bot ports.BotID, prompt, crid string, from *string, class ports.QueueClass) (ports.PromptOut, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.seeds = append(a.seeds, seedCall{string(bot), prompt, crid, from != nil, class})
	return a.onSeed(len(a.seeds))
}

func (a *scriptedAgy) BindAgySession(_ context.Context, run db.Run, host string) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.binds = append(a.binds, run.ID+"@"+host)
	if a.onBind != nil {
		return a.onBind()
	}
	return nil
}

func newAgyEnv(t *testing.T) (*baseEnv, *scriptedAgy, *sql.DB) {
	t.Helper()
	store, path := testdb.ShadowStore(t, fromBaseSeed+`
INSERT INTO conversations (id, bot_id, created_at) VALUES ('cag','ag','2026-01-01T00:00:00.000Z');`)
	raw, err := sql.Open("sqlite", "file:"+path+"?_pragma=busy_timeout(10000)")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { raw.Close() })
	h := newFakeHost()
	r := NewRunner(store, h)
	life, agy := &fakeLife{store: store}, &scriptedAgy{}
	b := NewBaseService(store, life, AgyBase{Copies: agy, Prompts: agy, Sessions: agy})
	b.timeout, b.seedTimeout, b.seedBindTimeout = 0, 0, 0
	b.wait = func(context.Context, time.Duration) bool {
		t.Error("unexpected poll wait")
		return false
	}
	b.Attach(r)
	a := NewAPI(store, r, h)
	a.SetBase(b)
	return &baseEnv{t: t, b: b, r: r, api: a, store: store, h: h, life: life}, agy, raw
}

func copyRows(t *testing.T, raw *sql.DB) string {
	t.Helper()
	var out string
	if err := raw.QueryRow("SELECT COALESCE(group_concat(id || '/' || bot_id || '/' || host || '/' || COALESCE(identity,'-') || '/' || purpose || '/' || COALESCE(run_id,'-'), ' '), '') FROM (SELECT * FROM agy_conversation_copies ORDER BY rowid)").Scan(&out); err != nil {
		t.Fatal(err)
	}
	return out
}

func TestAnAgyBaseIsACopyInTheBotsDirectoryRegisteredWithItsSnapshot(t *testing.T) {
	e, agy, raw := newAgyEnv(t)
	transcript := "/t.jsonl"
	e.endedSession("ag", "conv-1", &transcript)
	if v := e.lock("ag"); v["session_id"] != "copy-of-conv-1" || e.snap("ag").TranscriptPath != nil {
		t.Fatalf("the source's transcript is not the copy's: %v", v)
	}
	exec(t, e.store, "UPDATE projects SET host = 'box' WHERE id = 'p1'")
	exec(t, e.store, "UPDATE bots SET cwd = '/elsewhere', identity = 'ag2' WHERE id = 'ag'")
	agy.onClone = func() (string, error) { return "copy-2", nil }
	if v := e.lock("ag"); v["session_id"] != "copy-2" {
		t.Fatalf("%v", v)
	}
	if want := []cloneCall{{"local", "<nil>", "conv-1", "/p1"}, {"box", "ag2", "conv-1", "/elsewhere"}}; !reflect.DeepEqual(agy.clones, want) {
		t.Fatalf("clones = %+v", agy.clones)
	}
	if got := copyRows(t, raw); got != "copy-of-conv-1/ag/local/-/base/- copy-2/ag/box/ag2/base/-" {
		t.Fatalf("registered = %s", got)
	}
	if !reflect.DeepEqual(agy.sweeps, []string{"ag", "ag"}) {
		t.Fatalf("each new base sweeps the bot's old copies: %v", agy.sweeps)
	}
	if _, err := e.b.Clear(context.Background(), "ag"); err != nil {
		t.Fatal(err)
	}
	if e.snap("ag") != nil || !reflect.DeepEqual(agy.sweeps, []string{"ag", "ag", "ag"}) {
		t.Fatalf("clearing the base sweeps too: %v", agy.sweeps)
	}
}

func TestAnAgyCopyThatFailsIsAConflictAndKeepsTheOldBase(t *testing.T) {
	e, agy, raw := newAgyEnv(t)
	e.endedSession("ag", "conv-1", nil)
	e.lock("ag")
	before := copyRows(t, raw)
	for _, c := range []struct {
		err    error
		reason string
	}{
		{errors.New("could not move the copied conversation"), "base_snapshot_copy_failed"},
		{ports.NewPortError(ports.PortConflict, "stale host fence for local: generation 1, current 2"), "base_snapshot_copy_failed"},
		{errors.New(agycopy.SQLite3Missing + ": `local` 上沒有 sqlite3 指令"), "agy_sqlite3_missing"},
	} {
		agy.onClone = func() (string, error) { return "", c.err }
		_, e2 := e.b.Lock(context.Background(), "ag", "user")
		wantReason(t, e2, http.StatusConflict, c.reason)
		if e2.Body["error"] != "conflict" || e2.Body["bot_id"] != "ag" || e2.Body["host"] != "local" || e2.Body["cause"] != c.err.Error() {
			t.Fatalf("%+v", e2.Body)
		}
	}
	if e.snap("ag").SessionID != "copy-of-conv-1" || copyRows(t, raw) != before || len(agy.sweeps) != 1 {
		t.Fatalf("base=%+v copies=%s sweeps=%v", e.snap("ag"), copyRows(t, raw), agy.sweeps)
	}
}

func TestACopyAndItsSnapshotAreWrittenTogetherOrNotAtAll(t *testing.T) {
	e, agy, raw := newAgyEnv(t)
	e.endedSession("ag", "conv-1", nil)
	e.lock("ag")
	before := copyRows(t, raw)
	unchanged := func(why string) {
		t.Helper()
		if e.snap("ag").SessionID != "copy-of-conv-1" || copyRows(t, raw) != before || len(agy.sweeps) != 1 {
			t.Fatalf("%s: base=%+v copies=%s sweeps=%v", why, e.snap("ag"), copyRows(t, raw), agy.sweeps)
		}
	}
	agy.onClone = func() (string, error) { return "copy-2", nil }
	for _, table := range []string{"bot_base_snapshots", "agy_conversation_copies"} {
		if _, err := raw.Exec("CREATE TRIGGER refuse BEFORE INSERT ON " + table + " BEGIN SELECT RAISE(ABORT, 'refused by test'); END"); err != nil {
			t.Fatal(err)
		}
		if _, err := e.b.Lock(context.Background(), "ag", "user"); err == nil || err.Status != http.StatusBadGateway {
			t.Fatalf("%s: %+v", table, err)
		}
		unchanged(table)
		if _, err := raw.Exec("DROP TRIGGER refuse"); err != nil {
			t.Fatal(err)
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	agy.onClone = func() (string, error) { cancel(); return "copy-3", nil }
	if _, err := e.b.Lock(ctx, "ag", "user"); err == nil {
		t.Fatal("the caller left before the write began")
	}
	unchanged("canceled")
}

func (e *baseEnv) seedTurn(id, status string) {
	e.t.Helper()
	exec(e.t, e.store, "INSERT INTO turns (id, conversation_id, origin, status, delivery, created_at) VALUES (?,'cag','web',?,'pending','2026-12-02T09:00:00.000Z')", id, status)
}

func (e *baseEnv) bindTo(sid string) func() error {
	e.b.seedBindTimeout = time.Hour
	e.b.wait = func(context.Context, time.Duration) bool { return true }
	return func() error {
		exec(e.t, e.store, "UPDATE runs SET native_session_id = ? WHERE bot_id = 'ag' AND ended_at IS NULL", sid)
		return nil
	}
}

func TestAFreshAgyIsSeededOnceBeforeItsBaseIsLocked(t *testing.T) {
	for _, status := range []string{"completed", "completed_fallback"} {
		e, agy, raw := newAgyEnv(t)
		e.seedTurn("t-seed", status)
		agy.onSeed = func(int) (ports.PromptOut, error) { return ports.PromptOut{TurnID: "t-seed"}, nil }
		agy.onBind = e.bindTo("conv-new")
		if err := e.b.Ensure(context.Background(), "ag", "p1"); err != nil {
			t.Fatalf("%s: %+v", status, err)
		}
		if len(e.life.Calls()) != 1 || e.life.Calls()[0].restart || len(agy.binds) != 1 || !strings.HasSuffix(agy.binds[0], "@local") {
			t.Fatalf("calls=%v binds=%v", e.life.Calls(), agy.binds)
		}
		if len(agy.seeds) != 1 {
			t.Fatalf("seeds = %+v", agy.seeds)
		}
		seed := agy.seeds[0]
		if seed.bot != "ag" || seed.text != "建立排程基準對話，請只回 OK" || seed.relayed || seed.class != ports.QueueClassDaemonNotice || !strings.HasPrefix(seed.crid, "base-seed-") {
			t.Fatalf("seed = %+v", seed)
		}
		if s := e.snap("ag"); s == nil || s.SessionID != "copy-of-conv-new" || s.LockedBy != "schedule" {
			t.Fatalf("%+v", s)
		}
		if got := copyRows(t, raw); got != "copy-of-conv-new/ag/local/-/base/-" {
			t.Fatal(got)
		}
	}
}

func TestTwoBuildsForTheSameAgyBotMakeOneBase(t *testing.T) {
	e, agy, _ := newAgyEnv(t)
	e.seedTurn("t-seed", "completed")
	entered, gate := make(chan struct{}), make(chan struct{})
	agy.onSeed = func(int) (ports.PromptOut, error) {
		close(entered)
		<-gate
		return ports.PromptOut{TurnID: "t-seed"}, nil
	}
	agy.onBind = e.bindTo("conv-new")
	var wg sync.WaitGroup
	build := func() {
		defer wg.Done()
		if err := e.b.Ensure(context.Background(), "ag", "p1"); err != nil {
			t.Errorf("%+v", err)
		}
	}
	wg.Add(2)
	go build()
	<-entered
	go build()
	close(gate)
	wg.Wait()
	if len(agy.seeds) != 1 || len(agy.clones) != 1 || len(e.life.Calls()) != 1 || e.events("base_snapshot_progress") != 2 {
		t.Fatalf("seeds=%d copies=%d starts=%d progress=%d", len(agy.seeds), len(agy.clones), len(e.life.Calls()), e.events("base_snapshot_progress"))
	}
}

func TestASeedWaitsOnlyForARetryableRefusal(t *testing.T) {
	e, agy, _ := newAgyEnv(t)
	e.seedTurn("t-seed", "completed")
	agy.onBind = e.bindTo("conv-new")
	agy.onSeed = func(n int) (ports.PromptOut, error) {
		if n < 3 {
			return ports.PromptOut{}, ports.NewLcConflict("busy", map[string]any{"retryable": true})
		}
		return ports.PromptOut{TurnID: "t-seed"}, nil
	}
	var waits []time.Duration
	e.b.seedTimeout = time.Hour
	e.b.wait = func(_ context.Context, d time.Duration) bool { waits = append(waits, d); return true }
	if err := e.b.Ensure(context.Background(), "ag", "p1"); err != nil {
		t.Fatalf("%+v", err)
	}
	if len(agy.seeds) != 3 || agy.seeds[0].crid != agy.seeds[2].crid || !reflect.DeepEqual(waits, []time.Duration{2 * time.Second, 2 * time.Second, time.Second}) {
		t.Fatalf("a retry is the same request: %+v waits %v", agy.seeds, waits)
	}
	if SeedTimeout != 240*time.Second {
		t.Fatal(SeedTimeout)
	}
}

func TestASeedThatDoesNotWorkNamesItsReasonAndLocksNothing(t *testing.T) {
	sent := func(int) (ports.PromptOut, error) { return ports.PromptOut{TurnID: "t-seed"}, nil }
	refused := func(retryable bool) func(int) (ports.PromptOut, error) {
		return func(int) (ports.PromptOut, error) {
			return ports.PromptOut{}, ports.NewLcConflict("busy", map[string]any{"retryable": retryable})
		}
	}
	for name, c := range map[string]struct {
		status string
		send   func(int) (ports.PromptOut, error)
		stop   bool
		want   string
	}{
		"refused for good":          {"completed", refused(false), true, "種子訊息送不出去"},
		"refused until the timeout": {"completed", refused(true), false, "種子訊息送不出去"},
		"stopped while refused":     {"completed", refused(true), true, "daemon 正在關閉"},
		"turn failed":               {"failed", sent, false, "種子回合失敗或被撤回，agy 沒有建立對話"},
		"turn withdrawn":            {"", sent, false, "種子回合失敗或被撤回，agy 沒有建立對話"},
		"never answered":            {"in_flight", sent, false, "等了 0 秒，agy 還沒答完種子訊息（可能卡在登入或提問）"},
		"still queued":              {"queued", sent, false, "agy 還沒答完種子訊息"},
		"no conversation open":      {"completed", sent, false, "種子回合完成了，但讀不到 agy 的對話 id（pane 沒有開著對話檔）"},
	} {
		e, agy, raw := newAgyEnv(t)
		if c.status != "" {
			e.seedTurn("t-seed", c.status)
		}
		agy.onSeed = c.send
		if c.stop {
			e.b.seedTimeout = time.Hour
			e.b.wait = func(context.Context, time.Duration) bool { return false }
		}
		err := e.b.Ensure(context.Background(), "ag", "p1")
		wantReason(t, err, http.StatusConflict, "base_snapshot_create_failed")
		if msg, _ := err.Body["message"].(string); !strings.HasPrefix(msg, "找不到 ag 的基準快照，自動製作也失敗：") || !strings.Contains(msg, c.want) {
			t.Errorf("%s: %s", name, msg)
		}
		if e.snap("ag") != nil || copyRows(t, raw) != "" || len(agy.clones) != 0 {
			t.Errorf("%s: something was locked", name)
		}
		if msg, ok := e.b.tracker.RecentFailure("ag"); !ok || !strings.Contains(msg, c.want) {
			t.Errorf("%s: failure not kept: %q %v", name, msg, ok)
		}
	}
}

func TestAnAgyThatAlreadyHasAConversationIsNotSeeded(t *testing.T) {
	e, agy, _ := newAgyEnv(t)
	e.endedSession("ag", "conv-1", nil)
	if err := e.b.Ensure(context.Background(), "ag", "p1"); err != nil {
		t.Fatalf("%+v", err)
	}
	if len(agy.seeds) != 0 || len(e.life.Calls()) != 0 || e.snap("ag").SessionID != "copy-of-conv-1" {
		t.Fatalf("seeds=%v calls=%v", agy.seeds, e.life.Calls())
	}
}

func TestAnAgyRunFromTheBaseSweepsThePreviousCopyOnlyAfterItIsRunning(t *testing.T) {
	e, agy, _ := newAgyEnv(t)
	e.endedSession("ag", "conv-1", nil)
	e.lock("ag")
	s := e.fromBaseSchedule("ag", 0)
	occ := e.pending(s)
	if !e.dispatch(occ) {
		t.Fatal(e.statusErr(occ))
	}
	if calls := e.life.Calls(); len(calls) != 1 || *calls[0].opts.ForkSession != "copy-of-conv-1" || *calls[0].opts.ForkSourceBot != "ag" {
		t.Fatalf("%+v", calls)
	}
	if !reflect.DeepEqual(agy.sweeps, []string{"ag", "ag"}) {
		t.Fatalf("sweeps = %v", agy.sweeps)
	}
	e2, agy2, _ := newAgyEnv(t)
	e2.endedSession("ag", "conv-1", nil)
	e2.lock("ag")
	e2.life.err = ports.NewLcConflict("base_fork_failed", map[string]any{"reason": "base_fork_failed", "code": "base_fork_failed"})
	occ2 := e2.pending(e2.fromBaseSchedule("ag", 0))
	if e2.dispatch(occ2) || len(agy2.sweeps) != 1 {
		t.Fatalf("a copy that is gone must not run in the old conversation: sweeps %v", agy2.sweeps)
	}
	if status, why := e2.statusErr(occ2); status != "failed" || !strings.HasPrefix(why, "base_fork_failed") {
		t.Fatalf("%s %s", status, why)
	}
}

func TestReplacingParkedAgyBaseSweepsOldFork(t *testing.T) {
	e, agy, _ := newAgyEnv(t)
	e.endedSession("ag", "conv-1", nil)
	e.lock("ag")
	occ := e.pending(e.fromBaseSchedule("ag", 0))
	e.life.afterRun = func() {
		e.h.maint.SetHeld(&ports.WindowHeld{Resource: "maintenance", Owner: "test", Fence: 1, ExpiresAt: "2099-01-01T00:00:00.000Z"})
	}
	if e.dispatch(occ) {
		t.Fatal("queued in window")
	}
	e.life.afterRun = nil
	e.h.maint.SetHeld(nil)
	exec(t, e.store, "UPDATE bot_base_snapshots SET session_id='replacement' WHERE bot_id='ag'")
	if !e.dispatch(occ) || len(agy.sweeps) != 3 {
		t.Fatalf("sweeps = %v", agy.sweeps)
	}
}
