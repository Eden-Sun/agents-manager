package webpush

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/localfs"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports/portstest"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/testdb"
)

type fakeReadMarks struct {
	covered map[string]bool
}

func (f *fakeReadMarks) Covers(_ context.Context, botID, msgID string) (bool, error) {
	return f.covered[botID+":"+msgID], nil
}

type fakeTranslator struct {
	enabled bool
	delay   time.Duration
	text    string
	calls   atomic.Int32
	clock   ports.Clock
}

func (f *fakeTranslator) AutoTranslateEnabled(context.Context) bool { return f.enabled }
func (f *fakeTranslator) NeedsTranslate(text string) bool {
	return strings.Contains(text, "Deployed") || strings.Contains(text, "deployment")
}
func (f *fakeTranslator) Translate(ctx context.Context, _, _ string) (string, error) {
	f.calls.Add(1)
	if f.delay > 0 {
		if err := f.clock.Sleep(ctx, f.delay); err != nil {
			return "", err
		}
	}
	return f.text, nil
}

type fakePushWorth struct {
	scores []*float64
	idx    int
}

func (f *fakePushWorth) Evaluate(context.Context, PushWorthSample) (*float64, error) {
	if f.idx >= len(f.scores) {
		return nil, errors.New("boom")
	}
	v := f.scores[f.idx]
	f.idx++
	if v == nil {
		return nil, errors.New("boom")
	}
	return v, nil
}
func (f *fakePushWorth) ShouldNotifyProb(prob float64) bool { return prob >= 0.35 }

type fakeSnooze struct {
	until map[string]time.Time
}

func (f *fakeSnooze) SnoozedKeys(_ context.Context, now time.Time) map[string]bool {
	out := map[string]bool{}
	for k, u := range f.until {
		if u.After(now) {
			out[k] = true
		}
	}
	return out
}

type dbHarness struct {
	s       *Service
	http    *portstest.FakePushHTTPClient
	clock   *portstest.FakeClock
	store   *db.CoreStore
	dir     string
	sub     testSub
	readMrk *fakeReadMarks
}

func newDBHarness(t *testing.T, opts ...func(*Deps)) *dbHarness {
	t.Helper()
	store, _ := testdb.ShadowStore(t, `
INSERT INTO projects (id, path, label, host, created_at) VALUES ('p1', '/repo', 'proj', 'local', '2026-11-10T00:00:00Z');
INSERT INTO bots (id, project_id, name, kind, is_primary, managed_by, hook_token, created_at) VALUES ('b-primary', 'p1', '主力一號', 'claude', 1, 'user', 'tok-p', '2026-11-10T00:00:00Z');
INSERT INTO conversations (id, bot_id, created_at) VALUES ('conv-primary', 'b-primary', '2026-11-10T00:00:00Z');
INSERT INTO runs (id, bot_id, state, agent_status, started_at) VALUES ('run-primary', 'b-primary', 'running', 'idle', '2026-11-10T00:00:00Z');
`)
	rm := &fakeReadMarks{covered: map[string]bool{}}
	allOpts := append([]func(*Deps){func(d *Deps) {
		d.Store = store
		d.ReadMarks = rm
	}}, opts...)
	s, httpClient, clock, dir := newTestService(t, allOpts...)
	sub := freshTestSub(t, "https://push.example/m")
	if err := saveSubs(context.Background(), localfs.New(), dir, []Subscription{sub.sub}); err != nil {
		t.Fatal(err)
	}
	return &dbHarness{s: s, http: httpClient, clock: clock, store: store, dir: dir, sub: sub, readMrk: rm}
}

func (h *dbHarness) exec(t *testing.T, stmt string, args ...any) {
	t.Helper()
	if err := h.store.Write(context.Background(), func(q db.CoreConn) error {
		_, err := q.ExecContext(context.Background(), stmt, args...)
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

func (h *dbHarness) addTurn(t *testing.T, botID, convID, runID, turnID, text, class string, relayFrom *string) {
	t.Helper()
	hook := class == "hook"
	if hook {
		class = "user"
	}
	origin := "web"
	if hook {
		origin = "external"
	}
	h.exec(t, "INSERT INTO turns(id,conversation_id,run_id,origin,status,delivery,queue_class,created_at) VALUES(?,?,?,?,'completed','ok',?,'2026-11-10T00:00:00Z')", turnID, convID, runID, origin, class)
	if !hook {
		h.exec(t, "INSERT INTO messages(id,conversation_id,turn_id,role,content,source,relay_from,created_at) VALUES(?,?,?,'user','hi','web',?,'2026-11-10T00:00:00Z')", "u-"+turnID, convID, turnID, relayFrom)
	}
	h.exec(t, "INSERT INTO messages(id,conversation_id,turn_id,role,content,source,created_at) VALUES(?,?,?,'assistant',?,'hook','2026-11-10T00:00:01Z')", "m-"+turnID, convID, turnID, text)
}

func (h *dbHarness) lastPayload(t *testing.T) map[string]any {
	t.Helper()
	reqs := h.http.Requests()
	if len(reqs) == 0 {
		t.Fatal("expected at least 1 push request")
	}
	return decryptPushReq(t, h.sub, reqs[len(reqs)-1])
}

func turnEv(botID, turnID, status string) WsEvent {
	return WsEvent{
		Seq:  1,
		Kind: "turn_updated",
		Data: map[string]any{"bot_id": botID, "turn": map[string]any{"id": turnID, "status": status}},
	}
}

func TestPayloadTextAndURL(t *testing.T) {
	at := time.Date(2026, 11, 9, 0, 58, 0, 0, time.UTC)
	dur := int64(47_000)
	p := SchedulePayload("S3", "DON上班", "success", "done", at, "Asia/Taipei", &dur, "p1", "sch1", "occ1")
	if p["title"] != "S3 DON上班" || p["body"] != "✅ 08:58 完成（47 秒）" || p["url"] != "/?schedule=sch1&project=p1&occurrence=occ1" {
		t.Fatalf("unexpected payload: %+v", p)
	}
	if b := SchedulePayload("S3", "x", "failed", "done", at, "UTC", nil, "p", "s", "o")["body"].(string); !strings.HasPrefix(b, "❌ 失敗 00:58") {
		t.Fatalf("failed body=%q", b)
	}
	if b := SchedulePayload("S3", "x", "unknown", "unknown", at, "UTC", nil, "p", "s", "o")["body"].(string); !strings.Contains(b, "結果不明") {
		t.Fatalf("unknown body=%q", b)
	}
	if b := SchedulePayload("S3", "x", "refused", "done", at, "UTC", nil, "p", "s", "o")["body"].(string); !strings.Contains(b, "拒絕") {
		t.Fatalf("refused body=%q", b)
	}
}

func TestTerminalTransitionTriggersPushWithScheduleText(t *testing.T) {
	h := newDBHarness(t)
	h.s.SpawnSchedulePush(context.Background(), ScheduleTransition{
		ScheduleCode: "S3",
		ScheduleName: "DON上班",
		Outcome:      "success",
		Status:       "done",
		ProjectID:    "p1",
		ScheduleID:   "sch1",
		OccurrenceID: "occ1",
	})
	got := h.lastPayload(t)
	if got["title"] != "S3 DON上班" || !strings.HasPrefix(got["body"].(string), "✅ ") || !strings.Contains(got["url"].(string), "schedule=sch1") {
		t.Fatalf("got=%+v", got)
	}
}

func TestFirstLineAndAdmitDedupThrottleAndPresence(t *testing.T) {
	if got := FirstLine("\n  hello world \nsecond", 80); got != "hello world" {
		t.Fatalf("FirstLine=%q", got)
	}
	if got := FirstLine(strings.Repeat("字", 100), 80); len([]rune(got)) != 81 {
		t.Fatalf("expected 81 runes, got %d", len([]rune(got)))
	}
	if got := FirstLine("", 80); got != "" {
		t.Fatalf("empty FirstLine=%q", got)
	}
	clock := portstest.NewFakeClock(1_700_000_000_000)
	n := NewMainNotifier(clock)
	if !n.Admit("b", MainDone, "t1", false) {
		t.Fatal("first admit")
	}
	if n.Admit("b", MainDone, "t1", false) {
		t.Fatal("same turn must dedup")
	}
	if n.Admit("b", MainDone, "t2", false) {
		t.Fatal("30s throttle")
	}
	if !n.Admit("b", MainBlocked, "r1:1", false) {
		t.Fatal("done and blocked are independent")
	}
	if !n.Admit("other", MainDone, "t9", false) {
		t.Fatal("other bot independent")
	}
	if n.Admit("c", MainDone, "t1", true) {
		t.Fatal("watching must suppress")
	}
	if n.Admit("c", MainDone, "t1", false) {
		t.Fatal("suppressed turn must not replay")
	}
	p := MainPayload("b1", "foo", "專案甲", MainBlocked, "要繼續嗎？")
	if p["title"] != "foo（專案甲）" || p["body"] != "需要你回應：要繼續嗎？" || p["url"] != "/bots/b1" {
		t.Fatalf("MainPayload=%+v", p)
	}
	if MainPayload("b1", "foo", "", MainDone, "")["title"] != "foo" || MainPayload("b1", "foo", "專案甲", MainDone, "")["body"] != "回覆完成" {
		t.Fatal("MainPayload defaults")
	}
}

func TestPresenceAndDesktopAndPhoneSuppression(t *testing.T) {
	s, _, clock, _ := newTestService(t)
	b1 := "b1"
	s.RecordPresence("c1", Presence{BotID: &b1, Visible: true, IdleSecs: 5, Received: clock.MonoNow()})
	if !s.UserIsWatching("b1") || s.UserIsWatching("b2") || !s.UserIsPresent() || !s.DesktopInUse() || s.PhoneInForeground() {
		t.Fatal("desktop watching checks failed")
	}
	s.RecordPresence("c1", Presence{BotID: &b1, Visible: false, IdleSecs: 5, Received: clock.MonoNow()})
	if s.UserIsWatching("b1") || s.UserIsPresent() || s.DesktopInUse() {
		t.Fatal("invisible must not count")
	}
	s.RecordPresence("c1", Presence{BotID: &b1, Visible: true, IdleSecs: 61, Received: clock.MonoNow()})
	if s.UserIsWatching("b1") || s.UserIsPresent() || !s.DesktopInUse() {
		t.Fatal("61s idle: not watching/present, but desktop_in_use <= 180s")
	}
	s.RecordPresence("c1", Presence{BotID: &b1, Visible: true, IdleSecs: 181, Received: clock.MonoNow()})
	if s.DesktopInUse() {
		t.Fatal(">180s idle must not be desktop_in_use")
	}
	s.ClearPresence()
	s.RecordPresence("m1", Presence{Visible: true, IdleSecs: 300, Mobile: true, Received: clock.MonoNow()})
	if !s.PhoneInForeground() || s.DesktopInUse() || s.UserIsPresent() {
		t.Fatal("mobile presence mismatch")
	}
	clock.Advance(PresenceStale + time.Second)
	if s.PhoneInForeground() {
		t.Fatal("expired mobile presence must not count")
	}
}

func TestReadSuppressionAndCloseOnReadAndSinceRead(t *testing.T) {
	ctx := context.Background()
	h := newDBHarness(t)
	n := NewMainNotifier(h.clock)
	h.addTurn(t, "b-primary", "conv-primary", "run-primary", "r1", "ok", "user", nil)
	h.readMrk.covered["b-primary:m-r1"] = true
	h.s.HandleEvent(ctx, n, turnEv("b-primary", "r1", "completed"))
	if len(h.http.Requests()) != 0 {
		t.Fatal("already read reply must not push")
	}

	h.addTurn(t, "b-primary", "conv-primary", "run-primary", "r3", "ok", "user", nil)
	h.s.HandleEvent(ctx, NewMainNotifier(h.clock), turnEv("b-primary", "r3", "completed"))
	if len(h.http.Requests()) != 1 {
		t.Fatalf("expected 1 push, got %d", len(h.http.Requests()))
	}
	pushed := h.lastPayload(t)
	h.readMrk.covered["b-primary:m-r3"] = true
	h.s.OnBotRead(ctx, "b-primary")
	if len(h.http.Requests()) != 2 {
		t.Fatalf("expected close push, got %d", len(h.http.Requests()))
	}
	closed := h.lastPayload(t)
	if closed["tag"] != pushed["tag"] || closed["close"] != true {
		t.Fatalf("closed=%+v", closed)
	}

	h.s.OnBotRead(ctx, "bx")
	h.clock.Advance(2 * time.Millisecond)
	opened := h.clock.MonoNow()
	if h.s.IsRead(ctx, "bx", ReadTarget{Kind: ReadTargetSince, Since: opened}) {
		t.Fatal("read before opened must not count")
	}
	h.s.OnBotRead(ctx, "bx")
	if !h.s.IsRead(ctx, "bx", ReadTarget{Kind: ReadTargetSince, Since: opened}) {
		t.Fatal("read after opened must count")
	}
}

func TestReadDuringDelayCancelsPush(t *testing.T) {
	ctx := context.Background()
	delay := 300 * time.Millisecond
	h := newDBHarness(t, func(d *Deps) { d.ReadDelay = &delay })
	n := NewMainNotifier(h.clock)
	h.addTurn(t, "b-primary", "conv-primary", "run-primary", "r2", "ok", "user", nil)

	done := make(chan struct{})
	go func() {
		h.s.HandleEvent(ctx, n, turnEv("b-primary", "r2", "completed"))
		close(done)
	}()
	h.clock.BlockUntilWaiters(1)
	h.readMrk.covered["b-primary:m-r2"] = true
	h.clock.Advance(300 * time.Millisecond)
	<-done
	if len(h.http.Requests()) != 0 {
		t.Fatal("read during delay must cancel push")
	}
}

func TestPrimaryTurnDoneSystemTurnsAndBuiltinSlashAndCompaction(t *testing.T) {
	ctx := context.Background()
	h := newDBHarness(t)
	n := NewMainNotifier(h.clock)

	daemonFrom := "daemon"
	otherFrom := "other-bot"
	h.addTurn(t, "b-primary", "conv-primary", "run-primary", "t-daemon", "x", "daemon", &daemonFrom)
	h.addTurn(t, "b-primary", "conv-primary", "run-primary", "t-relay", "x", "relay", &otherFrom)
	h.addTurn(t, "b-primary", "conv-primary", "run-primary", "t-hook", "x", "hook", nil)
	for _, id := range []string{"t-daemon", "t-relay", "t-hook"} {
		h.s.HandleEvent(ctx, n, turnEv("b-primary", id, "completed"))
	}
	if len(h.http.Requests()) != 0 {
		t.Fatal("daemon/relay/hook turns must not push on completed")
	}
	h.s.HandleEvent(ctx, NewMainNotifier(h.clock), turnEv("b-primary", "t-hook", "failed"))
	if got := h.lastPayload(t); got["body"] != "回合失敗" {
		t.Fatalf("failed hook turn should push, got=%+v", got)
	}

	for _, cmd := range []string{"/compact", " /compact  ", "/compact keep", "/clear", "/CLEAR", "/model opus", "/effort max", "/remote-control"} {
		if !IsBuiltinSlash(cmd) {
			t.Fatalf("expected builtin slash: %q", cmd)
		}
	}
	for _, cmd := range []string{"", "compact", "/", "/review", "/simplify", "/home/me/x.log", "please /compact", "//compact"} {
		if IsBuiltinSlash(cmd) {
			t.Fatalf("unexpected builtin slash: %q", cmd)
		}
	}

	h.http.Reset()
	h.addTurn(t, "b-primary", "conv-primary", "run-primary", "c1", "ok", "user", nil)
	h.exec(t, "UPDATE messages SET content='/compact' WHERE id='u-c1'")
	h.s.HandleEvent(ctx, NewMainNotifier(h.clock), turnEv("b-primary", "c1", "completed"))
	h.s.HandleEvent(ctx, NewMainNotifier(h.clock), turnEv("b-primary", "c1", "failed"))
	if len(h.http.Requests()) != 0 {
		t.Fatal("builtin slash must not push even when failed")
	}

	h.exec(t, "INSERT INTO turns(id,conversation_id,run_id,origin,status,delivery,created_at) VALUES('auto','conv-primary','run-primary','external','failed','ok','2026-11-10T00:00:00Z')")
	h.exec(t, "INSERT INTO messages(id,conversation_id,turn_id,role,content,source,created_at) VALUES('n-auto','conv-primary','auto','system',?,'system','2026-11-10T00:00:00Z')", db.CompactNotePrefixes[1])
	h.s.HandleEvent(ctx, NewMainNotifier(h.clock), turnEv("b-primary", "auto", "failed"))
	if len(h.http.Requests()) != 0 {
		t.Fatal("compaction turn must not push")
	}

	for _, tc := range []struct {
		id     string
		prefix string
	}{
		{"warm", db.WarmCompactNotePrefix + "保留快取"},
		{"legacy-warm", db.LegacyWarmCompactNotePrefix + "保留快取"},
	} {
		h.exec(t, "INSERT INTO turns(id,conversation_id,run_id,origin,status,delivery,created_at) VALUES(?,'conv-primary','run-primary','external','failed','ok','2026-11-10T00:00:00Z')", tc.id)
		h.exec(t, "INSERT INTO messages(id,conversation_id,turn_id,role,content,source,created_at) VALUES(?,'conv-primary',?,'system',?,'system','2026-11-10T00:00:00Z')", "n-"+tc.id, tc.id, tc.prefix)
		h.s.HandleEvent(ctx, NewMainNotifier(h.clock), turnEv("b-primary", tc.id, "failed"))
		if len(h.http.Requests()) != 0 {
			t.Fatalf("warm compaction turn %s must not push", tc.id)
		}
	}

	h.addTurn(t, "b-primary", "conv-primary", "run-primary", "w2", "review 好了", "user", nil)
	h.exec(t, "UPDATE messages SET content='/review 這個 PR' WHERE id='u-w2'")
	h.s.HandleEvent(ctx, NewMainNotifier(h.clock), turnEv("b-primary", "w2", "completed"))
	if got := h.lastPayload(t); got["body"] != "review 好了" {
		t.Fatalf("skill slash turn should push, got=%+v", got)
	}
}

func TestTranslationLongBodyAndJevFilter(t *testing.T) {
	ctx := context.Background()
	enShort := "Deployed, all tests pass fine"
	enLong := "I finished the deployment of the new daemon build and all of the tests passed on the first try."

	tr := &fakeTranslator{enabled: true, text: "已部署完成，測試全數通過"}
	h := newDBHarness(t, func(d *Deps) {
		tr.clock = d.Clock
		d.Translator = tr
	})
	h.addTurn(t, "b-primary", "conv-primary", "run-primary", "t1", enShort, "user", nil)
	h.s.HandleEvent(ctx, NewMainNotifier(h.clock), turnEv("b-primary", "t1", "completed"))
	if got := h.lastPayload(t); got["body"] != "已部署完成，測試全數通過" || tr.calls.Load() != 1 {
		t.Fatalf("translated short=%+v calls=%d", got, tr.calls.Load())
	}

	tr.text = "第一行：部署完成\n第二行：測試通過"
	h.addTurn(t, "b-primary", "conv-primary", "run-primary", "t2", enLong, "user", nil)
	h.s.HandleEvent(ctx, NewMainNotifier(h.clock), turnEv("b-primary", "t2", "completed"))
	if got := h.lastPayload(t); got["body"] != LongBody {
		t.Fatalf("multiline translation must use LongBody, got=%+v", got)
	}

	tr.enabled = false
	h.addTurn(t, "b-primary", "conv-primary", "run-primary", "t3", strings.Repeat("中", 45), "user", nil)
	h.s.HandleEvent(ctx, NewMainNotifier(h.clock), turnEv("b-primary", "t3", "completed"))
	if got := h.lastPayload(t); got["body"] != LongBody {
		t.Fatalf("long single line must use LongBody, got=%+v", got)
	}

	low, high := 0.08, 0.91
	pw := &fakePushWorth{scores: []*float64{&low, &high, nil}}
	h2 := newDBHarness(t, func(d *Deps) { d.PushWorth = pw })
	n := NewMainNotifier(h2.clock)
	h2.addTurn(t, "b-primary", "conv-primary", "run-primary", "j-ack", "已分配任務", "user", nil)
	h2.addTurn(t, "b-primary", "conv-primary", "run-primary", "j-real", "已修好並推上 main", "user", nil)
	h2.addTurn(t, "b-primary", "conv-primary", "run-primary", "j-err", "Jev 500 回覆", "user", nil)
	h2.addTurn(t, "b-primary", "conv-primary", "run-primary", "j-off", "關閉過濾後直接推", "user", nil)

	h2.s.HandleEvent(ctx, n, turnEv("b-primary", "j-ack", "completed"))
	if len(h2.http.Requests()) != 0 {
		t.Fatal("low Jev score must suppress")
	}
	h2.s.HandleEvent(ctx, n, turnEv("b-primary", "j-real", "completed"))
	if len(h2.http.Requests()) != 1 || h2.lastPayload(t)["body"] != "已修好並推上 main" {
		t.Fatal("suppressed turn must release throttle so high score pushes immediately")
	}
	h2.s.HandleEvent(ctx, NewMainNotifier(h2.clock), turnEv("b-primary", "j-err", "completed"))
	if len(h2.http.Requests()) != 2 {
		t.Fatal("Jev error must fail-open")
	}
	_ = WritePrivate(ctx, localfs.New(), settingsPath(h2.dir), []byte(`{"main_bots":true,"jev_filter":false}`))
	h2.s.HandleEvent(ctx, NewMainNotifier(h2.clock), turnEv("b-primary", "j-off", "completed"))
	if len(h2.http.Requests()) != 3 {
		t.Fatal("jev_filter=false must push directly")
	}
}

func TestBlockedPrimaryAndOtherTopLevelFiltering(t *testing.T) {
	ctx := context.Background()
	h := newDBHarness(t)
	h.exec(t, "UPDATE runs SET agent_status='blocked' WHERE id='run-primary'")
	n := NewMainNotifier(h.clock)
	n.SetSettle(0)
	ev := func(botID, st string) WsEvent {
		return WsEvent{Kind: "bot_status", Data: map[string]any{"bot_id": botID, "run": map[string]any{"agent_status": st}}}
	}
	h.s.HandleEvent(ctx, n, ev("b-primary", "blocked"))
	h.s.HandleEvent(ctx, n, ev("b-primary", "blocked"))
	if len(h.http.Requests()) != 1 || !strings.HasPrefix(h.lastPayload(t)["body"].(string), "需要你回應") {
		t.Fatalf("blocked episode count=%d", len(h.http.Requests()))
	}

	h.exec(t, "INSERT INTO bots (id, project_id, name, kind, is_primary, managed_by, hook_token, created_at) VALUES ('b-other','p1','頂層一般','claude',0,'user','tok-o','t0')")
	h.exec(t, "INSERT INTO runs (id, bot_id, state, agent_status, started_at) VALUES ('r-other','b-other','running','blocked','t0')")
	h.exec(t, "INSERT INTO bots (id, project_id, name, kind, is_primary, managed_by, parent_bot_id, hook_token, created_at) VALUES ('b-child','p1','子代理','claude',0,'child','b-other','tok-c','t0')")
	h.exec(t, "INSERT INTO runs (id, bot_id, state, agent_status, started_at) VALUES ('r-child','b-child','running','blocked','t0')")
	h.exec(t, "INSERT INTO bots (id, project_id, name, kind, is_primary, managed_by, role, hook_token, created_at) VALUES ('b-sched','p1','排程專屬','claude',0,'user','scheduler','tok-s','t0')")
	h.exec(t, "INSERT INTO runs (id, bot_id, state, agent_status, started_at) VALUES ('r-sched','b-sched','running','blocked','t0')")

	h.http.Reset()
	h.s.HandleEvent(ctx, n, ev("b-other", "blocked"))
	h.s.HandleEvent(ctx, n, ev("b-child", "blocked"))
	h.s.HandleEvent(ctx, n, ev("b-sched", "blocked"))
	if len(h.http.Requests()) != 1 || h.lastPayload(t)["title"] != "頂層一般（proj）" {
		t.Fatalf("other top-level filter failed: reqs=%d", len(h.http.Requests()))
	}
}

func TestIncidentsSystemAlertsUpdatesResetCreditsAndAuthQuota(t *testing.T) {
	ctx := context.Background()
	h := newDBHarness(t)
	incN := NewIncidentNotifier(h.clock)

	hostOpen := map[string]any{"id": "inc_h1", "kind": "host_disconnected", "resource": "h1", "status": "open"}
	if !h.s.HandleIncident(ctx, incN, hostOpen) || h.lastPayload(t)["body"] != "h1 已斷線" {
		t.Fatal("host open push failed")
	}
	if h.s.HandleIncident(ctx, incN, hostOpen) {
		t.Fatal("duplicate open must be ignored")
	}
	hostRes := map[string]any{"id": "inc_h1", "kind": "host_disconnected", "resource": "h1", "status": "resolved"}
	if !h.s.HandleIncident(ctx, incN, hostRes) || h.lastPayload(t)["body"] != "h1 已恢復" {
		t.Fatal("host resolved push failed")
	}
	if h.s.HandleIncident(ctx, incN, hostRes) {
		t.Fatal("duplicate resolved must be ignored")
	}
	ghost := map[string]any{"id": "ghost", "kind": "host_disconnected", "resource": "h2", "status": "resolved"}
	if h.s.HandleIncident(ctx, incN, ghost) {
		t.Fatal("resolved without open must not push")
	}

	h.exec(t, "INSERT INTO projects (id, path, label, host, created_at) VALUES ('p-h3','/tmp/h3','h3p','h3','t0')")
	h.exec(t, "INSERT INTO projects (id, path, label, host, created_at, deleted_at) VALUES ('p-h3-del','/tmp/h3d','h3d','h3','t0','t1')")
	h.exec(t, "INSERT INTO bots (id, project_id, name, kind, is_primary, managed_by, hook_token, created_at) VALUES ('b-h3-norun','p-h3','無run','claude',0,'user','tok-h3-1','t0')")
	h.exec(t, "INSERT INTO bots (id, project_id, name, kind, is_primary, managed_by, hook_token, created_at, deleted_at) VALUES ('b-h3-del','p-h3','已刪bot','claude',0,'user','tok-h3-2','t0','t1')")
	h.exec(t, "INSERT INTO bots (id, project_id, name, kind, is_primary, managed_by, hook_token, created_at) VALUES ('b-h3-pdel','p-h3-del','已刪proj','claude',0,'user','tok-h3-3','t0')")
	hostH3 := map[string]any{"id": "inc_h3", "kind": "host_disconnected", "resource": "h3", "status": "open"}
	if !h.s.HandleIncident(ctx, incN, hostH3) || h.lastPayload(t)["body"] != "h3 已斷線（1 顆 bot 受影響）" {
		t.Fatalf("host h3 open body=%v", h.lastPayload(t)["body"])
	}

	swap, ok := SystemAlertNotice("ops_alert", map[string]any{"reason": "swap_rolled_back"})
	if !ok || swap["title"] != "換版失敗，已回滾" || swap["tag"] != "ops:swap_rolled_back" {
		t.Fatalf("swap alert=%+v ok=%v", swap, ok)
	}
	if _, ok := SystemAlertNotice("ops_alert", map[string]any{"reason": "check_failing"}); ok {
		t.Fatal("non-whitelisted reason must return false")
	}
	credit, ok := SystemAlertNotice("openai_credit_exhausted", nil)
	if !ok || credit["title"] != "OpenAI 餘額用完" || credit["tag"] != "ops:openai_credit_exhausted" {
		t.Fatalf("credit alert=%+v ok=%v", credit, ok)
	}
	if !ShouldPushSystemAlert(true, true, false) || ShouldPushSystemAlert(false, true, false) || ShouldPushSystemAlert(true, false, false) || ShouldPushSystemAlert(true, true, true) {
		t.Fatal("ShouldPushSystemAlert gate mismatch")
	}

	key, up, ok := UpdateNotice("upstream_update", map[string]any{"kind": "codex", "latest_version": "0.130.0", "notify": "update"})
	if !ok || key != "upstream:codex:0.130.0" || up["body"] != "codex CLI 有新版 0.130.0" {
		t.Fatalf("update notice=%q %+v %v", key, up, ok)
	}
	if BuildChanged(ctx, localfs.New(), h.dir, "aaa") {
		t.Fatal("first BuildChanged must be false")
	}
	if BuildChanged(ctx, localfs.New(), h.dir, "aaa") || !BuildChanged(ctx, localfs.New(), h.dir, "bbb") {
		t.Fatal("BuildChanged mismatch")
	}

	now := time.Date(2026, 11, 10, 0, 0, 0, 0, time.UTC)
	snooze := &fakeSnooze{until: map[string]time.Time{"mac/codex:co0": now.Add(time.Hour)}}
	h.s.d.ResetSnooze = snooze
	snap := map[string]any{"kinds": map[string]any{
		"mac/codex:co0": map[string]any{
			"limit_hit":     map[string]any{"at": "T1", "until": "2026-11-10T05:00:00Z"},
			"reset_credits": map[string]any{"available": int64(2)},
			"held_bots":     []any{"a", "b"},
		},
	}}
	if n := h.s.ScanResetCredits(ctx, snap, now); n != 0 {
		t.Fatalf("snoozed must not push, n=%d", n)
	}
	if n := h.s.ScanResetCredits(ctx, snap, now.Add(2*time.Hour)); n != 1 {
		t.Fatalf("after snooze must push once, n=%d", n)
	}
	if got := h.lastPayload(t); got["url"] != "/?reset_offer=mac%2Fcodex%3Aco0" {
		t.Fatalf("reset url=%+v", got)
	}
	if n := h.s.ScanResetCredits(ctx, snap, now.Add(2*time.Hour)); n != 0 {
		t.Fatal("same exhaustion must not re-push")
	}

	h.http.Reset()
	h.s.SpawnScheduleBotUnavailablePush(ctx, "S5", "每日報告", "bot 已刪除", "p1", "sch1", "occ1")
	h.s.SpawnScheduleBotUnavailablePush(ctx, "S5", "每日報告", "bot 已刪除", "p1", "sch1", "occ1")
	if len(h.http.Requests()) != 1 || h.lastPayload(t)["body"] != "綁定的 bot 不可用（bot 已刪除）" {
		t.Fatalf("sched unavailable=%d", len(h.http.Requests()))
	}

	h.http.Reset()
	for i := 1; i <= 3; i++ {
		h.exec(t, "INSERT INTO bots (id, project_id, name, kind, identity, hook_token, created_at) VALUES (?,'p1',?,'claude','cc1','tok','t0')", fmt.Sprintf("ab%d", i), fmt.Sprintf("w%d", i))
	}
	h.s.SpawnAuthPush(ctx, "local", "claude", "cc1")
	h.s.SpawnAuthPush(ctx, "local", "claude", "cc1")
	if len(h.http.Requests()) != 1 || h.lastPayload(t)["title"] != "claude cc1 被登出" || !strings.Contains(h.lastPayload(t)["body"].(string), "共 3 顆") {
		t.Fatalf("auth push reqs=%d", len(h.http.Requests()))
	}
	h.s.AuthQuota().ClearAuth("local", "claude", "cc1")
	h.s.SpawnAuthPush(ctx, "local", "claude", "cc1")
	if len(h.http.Requests()) != 2 {
		t.Fatal("after ClearAuth should push again")
	}

	h.http.Reset()
	bkt, u1, u2 := "five_hour", "2026-11-12T11:00:00Z", "2026-11-12T16:00:00Z"
	h.s.SpawnQuotaPush(ctx, "local", "codex:co0", &bkt, &u1, "local/codex:co0")
	h.s.SpawnQuotaPush(ctx, "local", "codex:co0", &bkt, &u1, "local/codex:co0")
	h.s.SpawnQuotaPush(ctx, "local", "codex:co0", &bkt, &u2, "local/codex:co0")
	if len(h.http.Requests()) != 2 || h.lastPayload(t)["title"] != "co0 5h 額度用完" {
		t.Fatalf("quota push reqs=%d", len(h.http.Requests()))
	}

	h.http.Reset()
	h.s.RecordPresence("m1", Presence{Visible: true, Mobile: true, Received: h.clock.MonoNow()})
	h.s.SpawnLoginExpiryPush(ctx, "local", "cc0", "3d", 1_795_363_200_000)
	if len(h.http.Requests()) != 0 {
		t.Fatal("phone fg must suppress login expiry without marking sent")
	}
	h.s.ClearPresence()
	h.s.SpawnLoginExpiryPush(ctx, "local", "cc0", "3d", 1_795_363_200_000)
	h.s.SpawnLoginExpiryPush(ctx, "local", "cc0", "3d", 1_795_363_200_000)
	h.s.SpawnLoginExpiryPush(ctx, "local", "cc0", "1d", 1_795_363_200_000)
	h.s.SpawnLoginExpiryPush(ctx, "local", "cc0", "expired", 1_795_363_200_000)
	if len(h.http.Requests()) != 3 || h.lastPayload(t)["title"] != "Claude 登入已過期" {
		t.Fatalf("login expiry reqs=%d", len(h.http.Requests()))
	}
	h.s.AuthQuota().ClearLoginExpiry("local", "cc0")
	h.s.SpawnLoginExpiryPush(ctx, "local", "cc0", "3d", 1_795_363_200_000)
	if len(h.http.Requests()) != 4 {
		t.Fatal("after ClearLoginExpiry should push again")
	}
}
