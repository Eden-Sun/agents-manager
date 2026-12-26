package pretranslate

import (
	"context"
	"net/http"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/api/apierr"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/eventbus"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports/portstest"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/testdb"
)

const (
	en   = "Deployed the new daemon build and all of the tests passed on the first try."
	zh   = "這是中文的回覆，不需要翻譯喔。"
	seed = `INSERT INTO projects (id,path,label,created_at) VALUES ('p','/tmp/p','p','t');
INSERT INTO bots (id,project_id,name,kind,hook_token,created_at) VALUES ('b','p','預翻測試','claude','tok','t');
INSERT INTO conversations (id,bot_id,created_at) VALUES ('c','b','t');`
)

type call struct{ id, content string }

type fakeTranslator struct {
	mu         sync.Mutex
	auto       bool
	autoSeq    []bool
	calls      []call
	result     *apierr.Error
	block      chan struct{}
	active     int
	peak       int
	worthCalls int
}

func (f *fakeTranslator) AutoOn(context.Context) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.autoSeq) > 0 {
		v := f.autoSeq[0]
		f.autoSeq = f.autoSeq[1:]
		return v
	}
	return f.auto
}

func (f *fakeTranslator) Worth(content string) bool {
	f.mu.Lock()
	f.worthCalls++
	f.mu.Unlock()
	return content != zh
}

func (f *fakeTranslator) Translate(_ context.Context, id, content string) (map[string]any, *apierr.Error) {
	f.mu.Lock()
	f.calls = append(f.calls, call{id, content})
	f.active++
	f.peak = max(f.peak, f.active)
	block, result := f.block, f.result
	f.mu.Unlock()
	if block != nil {
		<-block
	}
	f.mu.Lock()
	f.active--
	f.mu.Unlock()
	if result != nil {
		return nil, result
	}
	return map[string]any{"translation": "你好世界", "cached": false}, nil
}

func (f *fakeTranslator) IsQualityRejection(e *apierr.Error) bool {
	return e != nil && e.Status == http.StatusUnprocessableEntity && e.Body["error"] == "translate_rejected"
}

func (f *fakeTranslator) n() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.calls)
}

func (f *fakeTranslator) worthN() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.worthCalls
}

type env struct {
	ctx   context.Context
	t     *testing.T
	store *db.CoreStore
	clock *portstest.FakeClock
	bus   *eventbus.Bus
	f     *fakeTranslator
	p     *Pretranslator
}

func setup(t *testing.T, auto bool) *env {
	t.Helper()
	store, _ := testdb.ShadowStore(t, seed)
	e := &env{ctx: context.Background(), t: t, store: store, clock: portstest.NewFakeClock(1791115200000), bus: eventbus.NewBus(), f: &fakeTranslator{auto: auto}}
	e.p = New(Deps{Clock: e.clock, Store: store, Events: e.bus, Translator: e.f})
	return e
}

func (e *env) insert(id, role, content string, incomplete int64, rewound bool, source string) {
	e.t.Helper()
	var rewoundAt any
	if rewound {
		rewoundAt = db.Now()
	}
	if err := e.store.Write(e.ctx, func(q db.CoreConn) error {
		_, err := q.ExecContext(e.ctx, "INSERT INTO messages(id,conversation_id,role,content,source,incomplete,rewound_at,created_at) VALUES(?,?,?,?,?,?,?,?)", id, "c", role, content, source, incomplete, rewoundAt, db.Now())
		return err
	}); err != nil {
		e.t.Fatal(err)
	}
}

func worth(content string) bool { return content != zh }

func TestEligibilityMirrorsTheWebRules(t *testing.T) {
	if !Eligible("assistant", en, false, false, "transcript", worth) {
		t.Fatal("an English assistant reply is eligible")
	}
	if Eligible("user", en, false, false, "web", worth) {
		t.Fatal("使用者自己的訊息不翻")
	}
	if Eligible("assistant", en, true, false, "hook", worth) {
		t.Fatal("未完整不翻")
	}
	if Eligible("assistant", en, false, true, "transcript", worth) {
		t.Fatal("撤回的不翻")
	}
	if Eligible("assistant", en, false, false, "terminal_fallback", worth) {
		t.Fatal("備援抓的不翻")
	}
	if Eligible("assistant", zh, false, false, "hook", worth) {
		t.Fatal("主要是中文不翻")
	}
	if Eligible("assistant", "   ", false, false, "hook", func(string) bool { return true }) {
		t.Fatal("空白不翻")
	}
}

func TestALandedReplyIsTranslatedOnce(t *testing.T) {
	e := setup(t, true)
	e.insert("m-pre-1", "assistant", en, 0, false, "transcript")
	e.p.Pretranslate(e.ctx, "m-pre-1")
	if !slices.Equal(e.f.calls, []call{{"m-pre-1", en}}) {
		t.Fatalf("落地就翻一次: %+v", e.f.calls)
	}
}

func TestAutoOffDoesNothing(t *testing.T) {
	e := setup(t, false)
	e.insert("m-pre-3", "assistant", en, 0, false, "transcript")
	e.p.Pretranslate(e.ctx, "m-pre-3")
	if e.f.n() != 0 {
		t.Fatal("auto 關著行為不變：不翻")
	}
}

func TestAutoTurnedOffWhileWaitingForASlotDoesNothing(t *testing.T) {
	e := setup(t, true)
	e.insert("m-late", "assistant", en, 0, false, "transcript")
	e.f.autoSeq = []bool{true, false}
	e.p.Pretranslate(e.ctx, "m-late")
	if e.f.n() != 0 {
		t.Fatal("auto is checked again after the slot is taken")
	}
}

func TestIneligibleMessagesAreNotSent(t *testing.T) {
	e := setup(t, true)
	e.insert("m-u", "user", en, 0, false, "web")
	e.insert("m-inc", "assistant", en, 1, false, "hook")
	e.insert("m-rw", "assistant", en, 0, true, "transcript")
	e.insert("m-fb", "assistant", en, 0, false, "terminal_fallback")
	e.insert("m-zh", "assistant", zh, 0, false, "hook")
	for _, id := range []string{"m-u", "m-inc", "m-rw", "m-fb", "m-zh", "m-missing"} {
		e.p.Pretranslate(e.ctx, id)
	}
	if e.f.n() != 0 {
		t.Fatalf("calls = %+v", e.f.calls)
	}
}

func TestFailurePausesPretranslateInsteadOfRetryingEveryMessage(t *testing.T) {
	e := setup(t, true)
	e.f.result = &apierr.Error{Status: http.StatusBadGateway, Body: map[string]any{"error": "upstream", "status": 500}}
	e.insert("m-f1", "assistant", en, 0, false, "transcript")
	e.insert("m-f2", "assistant", en, 0, false, "transcript")
	e.p.Pretranslate(e.ctx, "m-f1")
	e.p.Pretranslate(e.ctx, "m-f2")
	if e.f.n() != 1 {
		t.Fatal("失敗後冷卻中，後面的落地訊息不再送")
	}
	e.clock.Advance(FailureCooldown - time.Millisecond)
	e.p.Pretranslate(e.ctx, "m-f2")
	if e.f.n() != 1 {
		t.Fatal("still cooling down a millisecond early")
	}
	e.clock.Advance(time.Millisecond)
	e.f.result = nil
	e.p.Pretranslate(e.ctx, "m-f2")
	if e.f.n() != 2 {
		t.Fatal("冷卻過了就照常翻")
	}
}

func TestQualityRejectionDoesNotCoolDownButA500Does(t *testing.T) {
	e := setup(t, true)
	e.f.result = &apierr.Error{Status: http.StatusUnprocessableEntity, Body: map[string]any{"error": "translate_rejected", "reason": "untranslated"}}
	e.insert("m-q1", "assistant", en, 0, false, "transcript")
	e.insert("m-q2", "assistant", "Rolled back the migration because the schema check reported a mismatch in two tables.", 0, false, "transcript")
	e.p.Pretranslate(e.ctx, "m-q1")
	if e.p.cooldownUntil != 0 {
		t.Fatal("品質沒過不進冷卻")
	}
	before := e.f.n()
	e.p.Pretranslate(e.ctx, "m-q2")
	if e.f.n() <= before {
		t.Fatal("後面的訊息照翻")
	}
	e.f.result = &apierr.Error{Status: http.StatusBadGateway, Body: map[string]any{"error": "upstream"}}
	e.insert("m-q3", "assistant", "Merged the branch and then deleted the stale worktrees that were left behind.", 0, false, "transcript")
	e.p.Pretranslate(e.ctx, "m-q3")
	if e.p.cooldownUntil != e.clock.Now().UnixMilli()+FailureCooldown.Milliseconds() {
		t.Fatalf("500 進冷卻: %d", e.p.cooldownUntil)
	}
}

func TestAtMostTwoTranslationsRunAtOnce(t *testing.T) {
	e := setup(t, true)
	e.f.block = make(chan struct{})
	for _, id := range []string{"m1", "m2", "m3"} {
		e.insert(id, "assistant", en, 0, false, "transcript")
	}
	var wg sync.WaitGroup
	for _, id := range []string{"m1", "m2", "m3"} {
		wg.Add(1)
		go func() {
			defer wg.Done()
			e.p.Pretranslate(e.ctx, id)
		}()
	}
	deadline := time.Now().Add(5 * time.Second)
	for e.f.n() < MaxInFlight && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	time.Sleep(50 * time.Millisecond)
	if e.f.n() != MaxInFlight {
		t.Fatalf("only two upstream calls in flight: %d", e.f.n())
	}
	close(e.f.block)
	wg.Wait()
	if e.f.n() != 3 || e.f.peak != MaxInFlight {
		t.Fatalf("calls=%d peak=%d", e.f.n(), e.f.peak)
	}
}

func TestTheLoopTranslatesEachLandedMessageAndJoinsAtShutdown(t *testing.T) {
	e := setup(t, true)
	e.insert("m-run", "assistant", en, 0, false, "transcript")
	ctx, cancel := context.WithCancel(e.ctx)
	done := make(chan struct{})
	go func() {
		e.p.Run(ctx)
		close(done)
	}()
	deadline := time.Now().Add(5 * time.Second)
	for e.bus.Listeners() == 0 && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	emit := func(kind string, payload any) {
		if err := e.bus.Emit(e.ctx, kind, payload); err != nil {
			t.Fatal(err)
		}
	}
	emit(eventbus.KindBotStatus, map[string]any{"message": map[string]any{"id": "m-run"}})
	emit(eventbus.KindMessageAdded, map[string]any{"message": map[string]any{"id": 7}})
	emit(eventbus.KindMessageAdded, map[string]any{"bot_id": "b"})
	emit(eventbus.KindMessageAdded, map[string]any{"message": map[string]any{"id": "m-run"}})
	for e.f.n() == 0 && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	cancel()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("the loop must leave on shutdown")
	}
	if !slices.Equal(e.f.calls, []call{{"m-run", en}}) {
		t.Fatalf("only message_added with a string id is translated: %+v", e.f.calls)
	}
	if e.bus.Listeners() != 0 {
		t.Fatal("the subscription is closed at shutdown")
	}
}

func TestPretranslateConstants(t *testing.T) {
	t.Parallel()
	if MaxInFlight != 2 || FailureCooldown != 120*time.Second {
		t.Fatal("pretranslate constants drifted")
	}
}

func TestRunBoundsWaitingGoroutinesAndMessageLoads(t *testing.T) {
	e := setup(t, true)
	e.f.block = make(chan struct{})
	const total = 100
	ids := make([]string, total)
	for i := range total {
		id := "m-burst-" + string(rune('a'+i/26)) + string(rune('a'+i%26))
		ids[i] = id
		e.insert(id, "assistant", en, 0, false, "transcript")
	}
	ctx, cancel := context.WithCancel(e.ctx)
	done := make(chan struct{})
	go func() {
		e.p.Run(ctx)
		close(done)
	}()
	deadline := time.Now().Add(5 * time.Second)
	for e.bus.Listeners() == 0 && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	for _, id := range ids {
		if err := e.bus.Emit(e.ctx, eventbus.KindMessageAdded, map[string]any{"message": map[string]any{"id": id}}); err != nil {
			t.Fatal(err)
		}
	}
	for e.f.n() < MaxInFlight && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	time.Sleep(50 * time.Millisecond)
	if got := e.f.worthN(); got > MaxInFlight {
		cancel()
		close(e.f.block)
		<-done
		t.Fatalf("loaded and checked %d messages while only %d slots are available", got, MaxInFlight)
	}
	cancel()
	close(e.f.block)
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("Run did not exit on shutdown")
	}
}
