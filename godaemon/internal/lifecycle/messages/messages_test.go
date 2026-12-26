package messages

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/appstate"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/eventbus"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports/portstest"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/testdb"
)

const seed = `
INSERT INTO projects (id, path, label, host, created_at) VALUES ('p','/p','p','local','t'), ('p2','/p2','remote','mac2','t');
INSERT INTO bots (id, project_id, name, kind, hook_token, created_at) VALUES ('b','p','b','claude','h1','t'), ('b2','p2','b2','claude','h2','t');
INSERT INTO conversations (id, bot_id, created_at) VALUES ('c','b','t');
INSERT INTO runs (id, bot_id, state, agent_status, pane_id, agent_name, started_at) VALUES ('r','b','running','idle','pane','renamed-away','t'), ('r2','b2','running','idle','pane','agent','t');
`

type recorder struct {
	mu    sync.Mutex
	calls []string
}

func (r *recorder) add(s string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.calls = append(r.calls, s)
}

func (r *recorder) take() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := r.calls
	r.calls = nil
	return out
}

func (r *recorder) ChildDoneAfterCompletedTurn(turn ports.TurnID) { r.add("child_done:" + turn) }
func (r *recorder) ScheduleFlushQueued(bot ports.BotID)           { r.add("flush:" + bot) }
func (r *recorder) ScheduleDeferredLive(bot ports.BotID)          { r.add("deferred_live:" + bot) }
func (r *recorder) BotStatusChanged(_ context.Context, bot ports.BotID) error {
	r.add("bot_status:" + bot)
	return nil
}

type env struct {
	s     *Service
	store *db.CoreStore
	raw   *sql.DB
	rec   *recorder
	clock *portstest.FakeClock
	tasks *appstate.Background
	ws    *eventbus.Receiver[eventbus.WsEvent]
	turns *eventbus.Receiver[eventbus.TurnEvent]
}

func newEnv(t *testing.T) *env {
	t.Helper()
	store, shadowPath := testdb.ShadowStore(t, seed)
	raw, err := sql.Open("sqlite", "file:"+shadowPath+"?_pragma=busy_timeout(0)&_pragma=journal_mode(WAL)")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { raw.Close() })
	e := &env{store: store, raw: raw, rec: &recorder{}, clock: portstest.NewFakeClock(0), tasks: appstate.NewBackground()}
	t.Cleanup(func() {
		e.tasks.Stop()
		e.tasks.Wait()
	})
	bus, turnBus := eventbus.NewBus(), eventbus.NewTurnBus()
	e.ws, e.turns = bus.Subscribe(), turnBus.Subscribe()
	e.s, err = New(Deps{Store: store, Bus: bus, Turns: turnBus, Status: e.rec, Hooks: e.rec, Clock: e.clock, Tasks: e.tasks})
	if err != nil {
		t.Fatal(err)
	}
	return e
}

func (e *env) exec(t *testing.T, stmt string, args ...any) {
	t.Helper()
	if _, err := e.raw.Exec(stmt, args...); err != nil {
		t.Fatal(err)
	}
}

func (e *env) count(t *testing.T, stmt string) int {
	t.Helper()
	var n int
	if err := e.raw.QueryRow(stmt).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func (e *env) hideConversations(t *testing.T) {
	e.exec(t, "ALTER TABLE conversations RENAME TO conversations_hidden")
}

func (e *env) showConversations(t *testing.T) {
	e.exec(t, "ALTER TABLE conversations_hidden RENAME TO conversations")
}

func (e *env) turn(t *testing.T, id, status string, completedAt any) {
	t.Helper()
	e.exec(t, "INSERT INTO turns (id, conversation_id, origin, status, delivery, created_at, completed_at, prompt_text) VALUES (?,'c','web',?,'unknown','t',?,'secret prompt')", id, status, completedAt)
}

func noEvent[T any](t *testing.T, r *eventbus.Receiver[T], why string) {
	t.Helper()
	if v, _, err := r.Poll(); !errors.Is(err, eventbus.ErrEmpty) {
		t.Fatalf("%s: got %+v err=%v", why, v, err)
	}
}

func next[T any](t *testing.T, r *eventbus.Receiver[T]) T {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	v, err := r.Recv(ctx)
	if err != nil {
		t.Fatal(err)
	}
	return v
}

func payload(t *testing.T, ev eventbus.WsEvent) map[string]any {
	t.Helper()
	var out map[string]any
	if err := json.Unmarshal(ev.Data(), &out); err != nil {
		t.Fatal(err)
	}
	return out
}

func TestUnreadableMessageOwnerDoesNotPersistOrPublishUntilRetry(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	m := NewMessage{ConversationID: "c", Role: "assistant", Content: "reply", Source: "hook"}
	e.hideConversations(t)
	_, err := e.s.Insert(ctx, m)
	e.showConversations(t)
	if err == nil {
		t.Fatal("owner lookup failure must be returned for retry")
	}
	if n := e.count(t, "SELECT COUNT(*) FROM messages"); n != 0 {
		t.Fatalf("failed attempt left %d rows", n)
	}
	noEvent(t, e.ws, "an unverified owner cannot be published")

	got, err := e.s.Insert(ctx, m)
	if err != nil {
		t.Fatal(err)
	}
	ev := next(t, e.ws)
	data := payload(t, ev)
	if ev.Kind != "message_added" || data["bot_id"] != "b" || data["message"].(map[string]any)["id"] != got.ID {
		t.Fatalf("event %s %v", ev.Kind, data)
	}
	noEvent(t, e.ws, "the retry emits exactly one message event")
}

func TestAnUnrelatedWriterBetweenTheOwnerReadAndTheInsertDoesNotLoseTheMessage(t *testing.T) {
	e := newEnv(t)
	var otherWrote bool
	e.s.afterOwnerRead = func(string) {
		_, err := e.raw.Exec("UPDATE projects SET label = 'x' WHERE id = 'p'")
		otherWrote = err == nil
	}
	m, err := e.s.Insert(context.Background(), NewMessage{ConversationID: "c", Role: "system", Content: "說明", Source: "system"})
	if err != nil {
		t.Fatal(err)
	}
	if otherWrote {
		t.Fatal("the insert holds the write lock from its owner read on; the other writer must wait")
	}
	if n := e.count(t, "SELECT COUNT(*) FROM messages"); n != 1 {
		t.Fatalf("rows=%d", n)
	}
	data := payload(t, next(t, e.ws))
	if data["bot_id"] != "b" || data["message"].(map[string]any)["id"] != m.ID {
		t.Fatalf("event %v", data)
	}
}

func TestInsertStoresEveryColumnAndReturnsTheRowSequence(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	snapshot, from, turnID := "screen", "share", "u"
	e.turn(t, "u", "in_flight", nil)
	m, err := e.s.Insert(ctx, NewMessage{ConversationID: "c", TurnID: &turnID, Role: "user", Content: "hi", Source: "web", Incomplete: true, Snapshot: &snapshot, RelayFrom: &from})
	if err != nil {
		t.Fatal(err)
	}
	if m.Seq == 0 || m.Incomplete != 1 || *m.TerminalSnapshot != "screen" || *m.RelayFrom != "share" || *m.TurnID != "u" || m.Source != "web" {
		t.Fatalf("row %+v", m)
	}
	if wire := payload(t, next(t, e.ws))["message"].(map[string]any); wire["source"] != "share" || wire["keep_warm"] != false || wire["reply_quote"] != nil {
		t.Fatalf("wire %v", wire)
	}
	relayTurn := "sender-turn"
	if err := e.store.Write(ctx, func(q db.CoreConn) error {
		tx, err := InsertTx(ctx, q, NewMessage{ConversationID: "c", Role: "user", Content: "relayed", Source: "web"})
		if err != nil {
			return err
		}
		if err := MarkRelayTurn(ctx, q, tx.ID, nil); err != nil {
			return err
		}
		return MarkRelayTurn(ctx, q, tx.ID, &relayTurn)
	}); err != nil {
		t.Fatal(err)
	}
	noEvent(t, e.ws, "the tx variant leaves emitting to its caller")
	if n := e.count(t, "SELECT COUNT(*) FROM messages WHERE content='relayed' AND relay_turn_id='sender-turn'"); n != 1 {
		t.Fatalf("relay_turn_id rows=%d", n)
	}
	if _, err := e.s.Insert(ctx, NewMessage{ConversationID: "nope", Role: "system", Content: "x", Source: "system"}); err == nil || !strings.Contains(err.Error(), "conversation nope has no owner") {
		t.Fatalf("err=%v", err)
	}
}

func TestConcurrentIdempotentInsertsWriteAndPublishOnce(t *testing.T) {
	e := newEnv(t)
	var wg sync.WaitGroup
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			m, err := e.s.InsertIdempotent(context.Background(), "c", "system", "once", "system", "key-1")
			if err != nil || m.ID != "key-1" || m.Content != "once" {
				t.Errorf("m=%+v err=%v", m, err)
			}
		}()
	}
	wg.Wait()
	if n := e.count(t, "SELECT COUNT(*) FROM messages"); n != 1 {
		t.Fatalf("rows=%d", n)
	}
	next(t, e.ws)
	noEvent(t, e.ws, "a duplicate key must not publish again")
}

func TestEmitTurnPublishesThenWakesTheQueueOnlyForTerminalTurns(t *testing.T) {
	cases := []struct {
		status      string
		completedAt any
		want        []string
	}{
		{"queued", nil, nil},
		{"in_flight", nil, nil},
		{"completed", "t", []string{"child_done:u", "bot_status:b", "flush:b", "deferred_live:b"}},
		{"completed_fallback", "t", []string{"child_done:u", "bot_status:b", "flush:b", "deferred_live:b"}},
		{"failed", nil, []string{"flush:b", "deferred_live:b"}},
	}
	for _, c := range cases {
		e := newEnv(t)
		e.turn(t, "u", c.status, c.completedAt)
		e.s.EmitTurn(context.Background(), "u")
		ev := next(t, e.ws)
		data := payload(t, ev)
		turn := data["turn"].(map[string]any)
		if _, leaked := turn["prompt_text"]; leaked || ev.Kind != "turn_updated" || data["bot_id"] != "b" || turn["status"] != c.status {
			t.Fatalf("%s: %s %v", c.status, ev.Kind, data)
		}
		if got := next(t, e.turns); got != (eventbus.TurnEvent{BotID: "b", TurnID: "u", Status: c.status, Delivery: "unknown"}) {
			t.Fatalf("%s: turn event %+v", c.status, got)
		}
		if got := e.rec.take(); !slices.Equal(got, c.want) {
			t.Fatalf("%s: effects %v, want %v", c.status, got, c.want)
		}
	}
}

func TestEmitTurnOfAMissingTurnPublishesNothingAndArmsNothing(t *testing.T) {
	e := newEnv(t)
	e.s.EmitTurn(context.Background(), "gone")
	noEvent(t, e.ws, "no row, no event")
	if e.clock.Waiters() != 0 {
		t.Fatal("a missing turn must not be retried")
	}
}

func TestUnreadableTurnOwnerDoesNotPublishAnEmptyOwnerAndRecovers(t *testing.T) {
	e := newEnv(t)
	e.turn(t, "u", "failed", nil)
	e.hideConversations(t)
	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	if err := e.s.TurnChanged(cancelled, "u"); err != nil {
		t.Fatal(err)
	}
	noEvent(t, e.turns, "a terminal event needs a readable owner")
	noEvent(t, e.ws, "do not publish turn_updated with an empty bot id")
	if got := e.rec.take(); got != nil {
		t.Fatalf("effects before the owner is known: %v", got)
	}
	e.showConversations(t)
	e.clock.Advance(2 * time.Second)
	if got := next(t, e.turns); got.TurnID != "u" || got.BotID != "b" {
		t.Fatalf("recovered %+v", got)
	}
	e.tasks.Wait()
	if got := e.rec.take(); !slices.Equal(got, []string{"flush:b", "deferred_live:b"}) {
		t.Fatalf("the real owner receives the queue wake-up: %v", got)
	}
}

func TestTurnEventRetryBacksOffAndKeepsOneTimerPerTurn(t *testing.T) {
	e := newEnv(t)
	e.turn(t, "u", "failed", nil)
	e.hideConversations(t)
	ctx := context.Background()
	e.s.EmitTurn(ctx, "u")
	e.s.EmitTurn(ctx, "u")
	if n := e.clock.Waiters(); n != 1 {
		t.Fatalf("timers=%d", n)
	}
	for i, delay := range []time.Duration{2, 5, 15, 30, 60, 60} {
		delay *= time.Second
		e.clock.Advance(delay - time.Millisecond)
		if n := e.clock.Waiters(); n != 1 {
			t.Fatalf("attempt %d fired before %s", i, delay)
		}
		e.clock.Advance(time.Millisecond)
		e.clock.BlockUntilWaiters(1)
	}
	noEvent(t, e.ws, "still unreadable")

	e.showConversations(t)
	e.s.EmitTurn(ctx, "u")
	next(t, e.turns)
	e.clock.Advance(time.Minute)
	e.tasks.Wait()
	noEvent(t, e.turns, "a timer armed before the successful emit must not publish again")

	e.hideConversations(t)
	e.s.EmitTurn(ctx, "u")
	e.showConversations(t)
	e.clock.Advance(2 * time.Second)
	next(t, e.turns)
}

func TestShutdownEndsAPendingTurnEventRetry(t *testing.T) {
	e := newEnv(t)
	e.hideConversations(t)
	e.s.EmitTurn(context.Background(), "u")
	e.tasks.Stop()
	if left := e.tasks.WaitFor(10 * time.Second); left != nil {
		t.Fatalf("unfinished %v", left)
	}
}

func TestHerdrSubscriptionBackoffResetsOnlyAfterAStableStream(t *testing.T) {
	current := 4 * time.Second
	short := 29 * time.Second
	stable := HerdrSubscribeStableFor
	if got := HerdrSubscribeRetryDelay(current, &short); got != current {
		t.Fatalf("short stream: %s", got)
	}
	if got := HerdrSubscribeRetryDelay(current, &stable); got != HerdrSubscribeInitialBackoff {
		t.Fatalf("stable stream: %s", got)
	}
	if got := HerdrSubscribeRetryDelay(current, nil); got != current {
		t.Fatalf("failed connect: %s", got)
	}
}

func TestCleanTitleDropsPlaceholdersAndSurroundingDashes(t *testing.T) {
	for raw, want := range map[string]string{"- Thinking - x - grok": "Thinking - x - grok", "  修 bug  ": "修 bug", "Claude Code": "", " - ": "", "bash": ""} {
		got, ok := CleanTitle(raw)
		if got != want || ok != (want != "") {
			t.Errorf("%q → %q %v", raw, got, ok)
		}
	}
	if NormalizeEventName("pane.agent_status_changed") != "pane_agent_status_changed" {
		t.Error("event name")
	}
}

func TestTitleWriteBackFindsTheRunByPaneNotByName(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	herdr := portstest.NewFakeHerdrPort(nil)
	title := func(run string) string {
		var s sql.NullString
		if err := e.raw.QueryRow("SELECT agent_title FROM runs WHERE id = ?", run).Scan(&s); err != nil {
			t.Fatal(err)
		}
		return s.String
	}
	poll := func(host, pane, text string) {
		herdr.SetAgent(ports.HerdrAgentInfo{Name: "agent", PaneID: pane, TerminalTitleStripped: &text})
		e.s.PollTitles(ctx, herdr, ports.HostFence{HostID: host}, "test", "test")
	}
	poll("local", "pane", "修 bug")
	if title("r") != "修 bug" || title("r2") != "" {
		t.Fatalf("local: %q %q", title("r"), title("r2"))
	}
	if got := e.rec.take(); !slices.Equal(got, []string{"bot_status:b"}) {
		t.Fatalf("effects %v", got)
	}
	poll("local", "pane", "修 bug")
	if got := e.rec.take(); got != nil {
		t.Fatalf("an unchanged title emits nothing: %v", got)
	}
	poll("mac2", "pane", "遠端標題")
	if title("r2") != "遠端標題" || title("r") != "修 bug" {
		t.Fatalf("remote: %q %q", title("r"), title("r2"))
	}
	poll("local", "pane-unknown", "不存在")
	if title("r") != "修 bug" {
		t.Fatalf("unknown pane wrote %q", title("r"))
	}
}

func TestAWatcherThatExitsOnItsOwnTakesThePanesStatusStateWithIt(t *testing.T) {
	p := NewPaneWatches()
	key := PaneKey{"local", "test", "pane-self-exit"}
	old, ok := p.Register(key, func() {})
	if !ok {
		t.Fatal("register")
	}
	if _, again := p.Register(key, func() {}); again {
		t.Fatal("one watcher per pane")
	}
	seq := p.NextStatusSeq(key)
	unlock, err := p.LockStatus(context.Background(), key)
	if err != nil {
		t.Fatal(err)
	}
	p.Forget(key, old, true)
	if p.Watching(key) || p.IsLatestStatus(key, seq) {
		t.Fatal("registration and status sequence must go")
	}
	entered := make(chan struct{})
	done := make(chan struct{})
	go func() {
		defer close(done)
		u2, err := p.LockStatus(context.Background(), key)
		if err != nil {
			t.Errorf("second lock: %v", err)
			return
		}
		close(entered)
		u2()
	}()
	select {
	case <-entered:
		unlock()
		<-done
		t.Fatal("second handler entered while first held status lock across Forget")
	case <-time.After(30 * time.Millisecond):
	}
	unlock()
	<-done
	if p.StatusLockCount() != 0 {
		t.Fatalf("status lock map leaked: %d", p.StatusLockCount())
	}
	newer, _ := p.Register(key, func() {})
	seq = p.NextStatusSeq(key)
	p.Forget(key, old, true)
	if !p.Watching(key) || !p.IsLatestStatus(key, seq) || newer == old {
		t.Fatal("an old watcher must not take the new one's state")
	}
}

func TestAWatcherThatLeavesBecauseTheHostIsUnreachableKeepsThePanesStatusState(t *testing.T) {
	p := NewPaneWatches()
	key := PaneKey{"local", "unreachable", "pane"}
	seq := p.NextStatusSeq(key)
	unlock, err := p.LockStatus(context.Background(), key)
	if err != nil {
		t.Fatal(err)
	}
	generation, _ := p.Register(key, func() {})
	p.Forget(key, generation, false)
	if p.Watching(key) || !p.IsLatestStatus(key, seq) || p.StatusLockCount() != 1 {
		t.Fatal("only the registration goes while the run is alive")
	}
	unlock()
	if p.StatusLockCount() != 0 {
		t.Fatalf("status lock map leaked: %d", p.StatusLockCount())
	}
}

func TestUnwatchCancelsTheWatcherAndNeverReusesAStatusSequence(t *testing.T) {
	p := NewPaneWatches()
	key := PaneKey{"local", "test", "pane"}
	var cancelled int
	p.Register(key, func() { cancelled++ })
	seq := p.NextStatusSeq(key)
	p.Unwatch(key)
	p.Unwatch(key)
	if cancelled != 1 || p.Watching(key) || p.IsLatestStatus(key, seq) {
		t.Fatalf("cancelled=%d", cancelled)
	}
	if p.NextStatusSeq(key) <= seq {
		t.Fatal("sequence numbers must stay global across forget")
	}
	p.ForgetStatusState(key)

	var wg sync.WaitGroup
	for range 32 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			ctx, cancel := context.WithCancel(context.Background())
			if generation, ok := p.Register(key, cancel); ok {
				p.NextStatusSeq(key)
				p.Forget(key, generation, true)
			}
			if unlock, err := p.LockStatus(ctx, key); err == nil {
				unlock()
			}
			p.Unwatch(key)
		}()
	}
	wg.Wait()
}

type probes map[string]bool

func (p probes) IsProbeWorkspace(_ context.Context, _ ports.HostID, _ ports.SessionID, ws string) bool {
	return p[ws]
}

func TestDetectionSkipsOnlyProbeWorkspaces(t *testing.T) {
	p := probes{"w-probe": true}
	for _, c := range []struct {
		data map[string]any
		want bool
	}{
		{map[string]any{"workspace_id": "w-probe"}, false},
		{map[string]any{"workspace_id": "w-child"}, true},
		{map[string]any{"agent": "grok"}, true},
	} {
		if got := DetectionWantsReconcile(context.Background(), p, "local", "test", c.data); got != c.want {
			t.Errorf("%v → %v", c.data, got)
		}
	}
}

type reconciler struct {
	recorder
	fail bool
}

func (r *reconciler) ReconcileHost(_ context.Context, host ports.HostID) error {
	if r.fail {
		return errors.New("session.snapshot refused")
	}
	return nil
}
func (r *reconciler) AutostartAfterReconcile(_ context.Context, host ports.HostID) {
	r.add("autostart:" + host)
}
func (r *reconciler) ScheduleDeferredPass(host ports.HostID) { r.add("deferred_pass:" + host) }

func TestReconcileAndAutostartPaysAutostartOnlyAfterSuccessAndRetriesFailures(t *testing.T) {
	ctx := context.Background()
	r := &reconciler{fail: true}
	if ReconcileAndAutostart(ctx, r, "local", true) {
		t.Fatal("failed reconcile")
	}
	if got := r.take(); !slices.Equal(got, []string{"deferred_pass:local"}) {
		t.Fatalf("a failed pass schedules its own retry and starts nothing: %v", got)
	}
	r.fail = false
	if !ReconcileAndAutostart(ctx, r, "local", true) || !slices.Equal(r.take(), []string{"autostart:local"}) {
		t.Fatal("owed autostart is paid on success")
	}
	if !ReconcileAndAutostart(ctx, r, "local", false) || r.take() != nil {
		t.Fatal("no autostart unless asked")
	}
}

func TestReplyQuoteParsesLikeSerde(t *testing.T) {
	good := `{"message_id":"m","who":"user","when":"09:54","quote":"q","extra":1}`
	if got := ParseReplyQuote(&good); got == nil || *got != (ReplyQuote{"m", "user", "09:54", "q"}) {
		t.Fatalf("got %+v", got)
	}
	for _, bad := range []string{`{"message_id":"m"}`, `{"Message_ID":"m","who":"u","when":"w","quote":"q"}`, "not json"} {
		if got := ParseReplyQuote(&bad); got != nil {
			t.Errorf("%s → %+v", bad, got)
		}
	}
}

func TestWireShapesPinned(t *testing.T) {
	goOnly := map[string]map[string]bool{"Turn": {"queue_class": true}}
	want := map[string][]string{
		"Turn":        {"id", "conversation_id", "run_id", "origin", "status", "delivery", "client_request_id", "native_session_id", "native_turn_id", "created_at", "completed_at", "delivery_verified", "auto_resend", "awaits_start", "awaits_idle", "start_error"},
		"MessageWire": {"id", "conversation_id", "turn_id", "role", "content", "source", "incomplete", "terminal_snapshot", "attachments_json", "relay_from", "relay_unverified", "created_at", "updated_at", "rewound_at", "sent_via", "keep_warm", "reply_quote", "seq"},
	}
	for name, wire := range map[string]reflect.Type{"Turn": reflect.TypeFor[TurnWire](), "MessageWire": reflect.TypeFor[MessageWire]()} {
		var got []string
		for i := range wire.NumField() {
			field := wire.Field(i).Tag.Get("json")
			if goOnly[name][field] {
				continue
			}
			got = append(got, field)
		}
		if !slices.Equal(got, want[name]) {
			t.Errorf("%s: Go %v, want %v", name, got, want[name])
		}
	}
}
