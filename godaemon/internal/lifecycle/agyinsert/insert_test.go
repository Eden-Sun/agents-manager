package agyinsert

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	deliv "github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/delivery"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports/portstest"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/testdb"
)

var (
	agyRule  = strings.Repeat("─", 30)
	restBox  = agyRule + "\n> \n" + agyRule + "\n"
	draftBox = agyRule + "\n> half typed\n" + agyRule + "\n"
	busyBox  = agyRule + "\n> \n" + agyRule + "\n  esc to cancel\n"
)

const reportedAt = int64(1_000_000)

type fakeBusy struct {
	waiting  bool
	restored int
	inserted int
}

func (b *fakeBusy) WaitingReportedAt(ports.RunID, ports.TurnID) (int64, bool) {
	return reportedAt, b.waiting
}
func (b *fakeBusy) Restore(context.Context, db.Run) error { b.restored++; return nil }
func (b *fakeBusy) NoteInserted(ports.RunID)              { b.inserted++ }

type fakePane struct {
	screens []string
	reads   int
	readErr error
}

func (p *fakePane) ReadStyled(context.Context, string, string, uint32) (string, error) {
	if p.readErr != nil {
		return "", p.readErr
	}
	s := p.screens[min(p.reads, len(p.screens)-1)]
	p.reads++
	return s, nil
}

type fakeHost struct {
	pane       *fakePane
	paneErr    error
	collected  bool
	collectErr error
	lastWrite  int64
	notReady   bool
	idle       bool
	idleErr    error
	outcome    deliv.Delivered
	deliverErr error
	onDeliver  func()
	never      bool
	typed      []string
	retries    int
	statuses   int
	added      []db.Message
	changed    []ports.TurnID
	emitted    []string
}

func (h *fakeHost) CollectHooks(context.Context, ports.BotID) (bool, error) {
	return h.collected, h.collectErr
}
func (h *fakeHost) BotHost(context.Context, ports.BotID) (string, error) { return "local", nil }
func (h *fakeHost) LastWrite(context.Context, db.Run, string) (int64, bool) {
	return h.lastWrite, true
}
func (h *fakeHost) PaneReadyForPrompt(context.Context, db.Bot, db.Run, string) error {
	if h.notReady {
		return errors.New("menu open")
	}
	return nil
}
func (h *fakeHost) PaneFor(context.Context, db.Run) (Pane, error) { return h.pane, h.paneErr }
func (h *fakeHost) PaneAgentIdle(context.Context, db.Run, string) (bool, error) {
	return h.idle, h.idleErr
}
func (h *fakeHost) DeliverQueued(_ context.Context, _ Pane, _ db.Run, _ db.Bot, text string) (deliv.Delivered, error) {
	h.typed = append(h.typed, text)
	if h.onDeliver != nil {
		h.onDeliver()
	}
	return h.outcome, h.deliverErr
}
func (h *fakeHost) NeverApplied(error) bool                       { return h.never }
func (h *fakeHost) StatusChanged(context.Context, ports.BotID)    { h.statuses++ }
func (h *fakeHost) ScheduleFlushRetry(ports.BotID, time.Duration) { h.retries++ }
func (h *fakeHost) MessageAdded(_ context.Context, _ ports.BotID, m db.Message) {
	h.added = append(h.added, m)
}
func (h *fakeHost) TurnChanged(_ context.Context, t ports.TurnID) { h.changed = append(h.changed, t) }
func (h *fakeHost) Emit(_ context.Context, kind string, _ map[string]any) {
	h.emitted = append(h.emitted, kind)
}

type autoClock struct{ *portstest.FakeClock }

func (c autoClock) Sleep(_ context.Context, d time.Duration) error {
	c.Advance(d)
	return nil
}

const insertSeed = `
INSERT INTO projects (id, path, label, host, created_at) VALUES ('p','/p','p','local','t');
INSERT INTO bots (id, project_id, name, kind, hook_token, created_at) VALUES ('b','p','b','agy','h1','t');
INSERT INTO conversations (id, bot_id, created_at) VALUES ('c','b','t');
INSERT INTO runs (id, bot_id, host, state, agent_status, pane_id, native_session_id, started_at) VALUES ('r','b','local','running','idle','pane-a','conv-1','t');
INSERT INTO turns (id, conversation_id, run_id, origin, status, delivery, created_at) VALUES ('t1','c','r','web','in_flight','ok','t');
INSERT INTO turns (id, conversation_id, origin, status, delivery, client_request_id, prompt_text, created_at) VALUES ('q1','c','web','queued','pending','crid','cancel the timer','t2');
INSERT INTO messages (id, conversation_id, turn_id, role, content, source, created_at) VALUES ('mq','c','q1','user','cancel the timer','web','t2');
CREATE TABLE IF NOT EXISTS codex_steers (bot_id TEXT NOT NULL, client_request_id TEXT NOT NULL, turn_id TEXT NOT NULL, text_hash TEXT NOT NULL, delivery TEXT NOT NULL, message_id TEXT, created_at TEXT NOT NULL, attachments_bound INTEGER NOT NULL DEFAULT 1, pending_attachments_json TEXT, PRIMARY KEY (bot_id, client_request_id));
`

type ifx struct {
	t     *testing.T
	store *db.CoreStore
	raw   *sql.DB
	busy  *fakeBusy
	host  *fakeHost
	in    *Inserter
	bot   db.Bot
	run   db.Run
	cur   db.Turn
	queue db.Turn
}

func newIfx(t *testing.T, extra string) *ifx {
	t.Helper()
	store, path := testdb.ShadowStore(t, insertSeed+extra)
	raw, err := sql.Open("sqlite", "file:"+path+"?_pragma=busy_timeout(5000)")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = raw.Close() })
	f := &ifx{t: t, store: store, raw: raw, busy: &fakeBusy{waiting: true},
		host: &fakeHost{pane: &fakePane{screens: []string{restBox}}, collected: true, idle: true, outcome: deliv.Delivered{Kind: deliv.Submitted}}}
	f.in, err = NewInserter(Deps{Store: store, Clock: autoClock{portstest.NewFakeClock(0)}, Held: NewHeld(), Busy: f.busy, Host: f.host,
		AgyDialog:   func(s string) (string, bool) { return "agy_dialog", strings.Contains(s, "Do you trust") },
		Recognizers: deliv.Recognizers{AgyBlockingDialog: func(string) bool { return false }}})
	if err != nil {
		t.Fatal(err)
	}
	f.reload()
	return f
}

func (f *ifx) reload() {
	f.t.Helper()
	ctx := context.Background()
	if err := f.store.Read(func(q db.CoreConn) error {
		bot, err := db.Fetch[db.Bot](ctx, q, "b")
		if err != nil {
			return err
		}
		run, err := db.Fetch[db.Run](ctx, q, "r")
		if err != nil {
			return err
		}
		cur, err := db.Fetch[db.Turn](ctx, q, "t1")
		if err != nil {
			return err
		}
		f.bot, f.run, f.cur = *bot, *run, *cur
		if queued, err := db.Fetch[db.Turn](ctx, q, "q1"); err == nil && queued != nil {
			f.queue = *queued
		}
		return nil
	}); err != nil {
		f.t.Fatal(err)
	}
}

func (f *ifx) exec(q string, args ...any) {
	f.t.Helper()
	if _, err := f.raw.Exec(q, args...); err != nil {
		f.t.Fatal(err)
	}
}

func (f *ifx) count(q string, args ...any) int {
	f.t.Helper()
	var n int
	if err := f.raw.QueryRow(q, args...).Scan(&n); err != nil {
		f.t.Fatal(err)
	}
	return n
}

func (f *ifx) insert() {
	f.t.Helper()
	if err := f.in.Insert(context.Background(), f.bot, f.run, f.cur, f.queue); err != nil {
		f.t.Fatal(err)
	}
}

func (f *ifx) held() string {
	code, _ := f.in.d.Held.Code("r")
	return code
}

func TestAUsersMessageGoesIntoTheWaitingTurnAsASupplement(t *testing.T) {
	f := newIfx(t, "")
	f.insert()
	if len(f.host.typed) != 1 || f.host.typed[0] != "cancel the timer" {
		t.Fatalf("typed = %v", f.host.typed)
	}
	if f.count("SELECT COUNT(*) FROM turns WHERE id='q1'") != 0 {
		t.Fatal("the queued turn is gone")
	}
	if f.count("SELECT COUNT(*) FROM messages WHERE id='mq' AND turn_id='t1' AND sent_via='supplement'") != 1 {
		t.Fatal("the message moved into the waiting turn as a supplement")
	}
	if f.count("SELECT COUNT(*) FROM codex_steers WHERE bot_id='b' AND client_request_id='crid' AND delivery='ok' AND message_id='mq' AND turn_id='t1'") != 1 {
		t.Fatal("the steer ledger records the delivery")
	}
	if len(f.host.added) != 1 || f.host.added[0].ID != "mq" || len(f.host.changed) != 1 || f.host.changed[0] != "t1" || f.host.emitted[0] != "resync" {
		t.Fatalf("events: %+v %v %v", f.host.added, f.host.changed, f.host.emitted)
	}
	if f.busy.inserted != 1 || f.busy.restored != 1 || f.in.IsInserting("r") {
		t.Fatal("busy tracker told, inserting cleared")
	}
	if f.host.retries != 1 {
		t.Fatal("the next queued message gets its own look", f.host.retries)
	}
}

func TestOnlyWhatTheUserTypedIsInserted(t *testing.T) {
	for name, extra := range map[string]string{
		"relayed":   "UPDATE messages SET relay_from='other-bot' WHERE id='mq';",
		"scheduled": "INSERT INTO schedules (id, project_id, bot_id, name, prompt, mode, tz, spec_json, created_at, updated_at) VALUES ('s','p','b','n','x','once','UTC','{}','t','t'); INSERT INTO schedule_occurrences (id, schedule_id, source, scheduled_for, generation, bot_id, prompt, turn_id, created_at, updated_at) VALUES ('o','s','scheduled','t',1,'b','x','q1','t','t');",
	} {
		f := newIfx(t, "")
		if _, err := f.raw.Exec(extra); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		f.insert()
		if len(f.host.typed) != 0 || f.host.retries != 0 || f.count("SELECT COUNT(*) FROM turns WHERE id='q1'") != 1 {
			t.Fatalf("%s: must keep waiting for full idle", name)
		}
	}
}

func TestNothingIsTypedUnlessAgyIsIdleAtAnEmptyPrompt(t *testing.T) {
	for name, c := range map[string]struct {
		set  func(*ifx)
		code string
	}{
		"statusline":        {func(f *ifx) { f.busy.waiting = false }, "working"},
		"draft":             {func(f *ifx) { f.host.pane.screens = []string{draftBox} }, "terminal_input"},
		"foreground":        {func(f *ifx) { f.host.pane.screens = []string{busyBox} }, "working"},
		"moving":            {func(f *ifx) { f.host.pane.screens = []string{restBox, "line\n" + restBox} }, "working"},
		"unreadable":        {func(f *ifx) { f.host.pane.readErr = errors.New("gone") }, "terminal_unreadable"},
		"no host":           {func(f *ifx) { f.host.paneErr = errors.New("ssh") }, "terminal_unreadable"},
		"not ready":         {func(f *ifx) { f.host.notReady = true }, "terminal_input"},
		"hooks pending":     {func(f *ifx) { f.host.collected = false }, "checking"},
		"hooks down":        {func(f *ifx) { f.host.collectErr = errors.New("spool") }, "hooks_unavailable"},
		"transcript grew":   {func(f *ifx) { f.host.lastWrite = reportedAt + 1 }, "working"},
		"not delivered":     {func(f *ifx) { f.cur.Delivery = "pending" }, "checking"},
		"run not idle":      {func(f *ifx) { f.exec("UPDATE runs SET agent_status='working' WHERE id='r'") }, "checking"},
		"another in-flight": {func(f *ifx) { f.exec("UPDATE turns SET delivery='unknown' WHERE id='t1'") }, "checking"},
	} {
		f := newIfx(t, "")
		c.set(f)
		f.insert()
		if len(f.host.typed) != 0 {
			t.Fatalf("%s: typed %v", name, f.host.typed)
		}
		if f.host.retries != 1 || f.held() != c.code {
			t.Fatalf("%s: retries=%d held=%q want %q", name, f.host.retries, f.held(), c.code)
		}
		if f.count("SELECT COUNT(*) FROM codex_steers") != 0 || f.count("SELECT COUNT(*) FROM turns WHERE id='q1'") != 1 {
			t.Fatalf("%s: nothing recorded", name)
		}
	}
}

func TestHooksAfterTheReportFromTheSameConversationHoldTheMessage(t *testing.T) {
	after := time.UnixMilli(reportedAt + 5).UTC().Format(time.RFC3339Nano)
	before := time.UnixMilli(reportedAt - 5).UTC().Format(time.RFC3339Nano)
	hook := func(id, at, conv string) string {
		return "INSERT INTO hook_events (id, bot_id, provider, source, body_json, received_at) VALUES ('" + id + "','b','agy','http','" +
			`{"received_at":"` + at + `","payload":{"hookEventName":"PreToolUse","conversationId":"` + conv + `"}}` + "','t');"
	}
	f := newIfx(t, hook("h1", before, "conv-1")+hook("h2", after, "subagent"))
	f.insert()
	if len(f.host.typed) != 1 {
		t.Fatal("older hooks and other conversations do not hold the message")
	}
	g := newIfx(t, hook("h3", after, "conv-1"))
	g.insert()
	if len(g.host.typed) != 0 || g.held() != "working" {
		t.Fatalf("a newer hook holds it: held=%q", g.held())
	}
}

func TestATurnThatChangesWhileTheScreenIsReadIsNotTypedInto(t *testing.T) {
	f := newIfx(t, "")
	f.in.d.OnRace = func(p, _ string) {
		if p == "agy_insert_after_screen" {
			f.exec("UPDATE turns SET delivery='unknown' WHERE id='t1'")
		}
	}
	f.insert()
	if len(f.host.typed) != 0 || f.host.retries != 1 {
		t.Fatal("a turn that changed is not typed into")
	}
}

func TestATypingRefusalLeavesItQueuedAndDropsThePendingLedger(t *testing.T) {
	for name, set := range map[string]func(*fakeHost){
		"not attempted": func(h *fakeHost) {
			h.outcome = deliv.Delivered{Kind: deliv.NotAttempted, Reason: "composer_busy", Retry: true}
		},
		"never applied": func(h *fakeHost) { h.deliverErr, h.never = errors.New("refused"), true },
	} {
		f := newIfx(t, "")
		set(f.host)
		f.insert()
		if f.host.retries != 1 || f.count("SELECT COUNT(*) FROM codex_steers") != 0 || f.count("SELECT COUNT(*) FROM turns WHERE id='q1'") != 1 {
			t.Fatalf("%s: stays queued with no ledger", name)
		}
		if f.in.IsInserting("r") {
			t.Fatalf("%s: inserting cleared", name)
		}
	}
}

func TestAnUnprovenInsertIsRecordedUnknownWithANoteAndNeverRetyped(t *testing.T) {
	for name, set := range map[string]func(*fakeHost){
		"unproven": func(h *fakeHost) { h.outcome = deliv.Delivered{Kind: deliv.Unproven, Reason: "still_in_box"} },
		"timeout":  func(h *fakeHost) { h.deliverErr = errors.New("timeout") },
	} {
		f := newIfx(t, "")
		set(f.host)
		f.insert()
		if f.count("SELECT COUNT(*) FROM codex_steers WHERE delivery='unknown'") != 1 {
			t.Fatalf("%s: ledger unknown", name)
		}
		if f.count("SELECT COUNT(*) FROM messages WHERE turn_id='t1' AND role='system' AND content=?", UnknownNote) != 1 || len(f.host.added) != 2 {
			t.Fatalf("%s: note added", name)
		}
		if len(f.host.typed) != 1 {
			t.Fatalf("%s: typed once", name)
		}
	}
	f := newIfx(t, "")
	f.host.outcome = deliv.Delivered{Kind: deliv.Unverified}
	f.insert()
	if f.count("SELECT COUNT(*) FROM codex_steers WHERE delivery='unverified'") != 1 || len(f.host.added) != 1 {
		t.Fatal("unverified is recorded without a note")
	}
}

func TestADaemonThatDiedBetweenTypingAndRecordingOnlyRecords(t *testing.T) {
	f := newIfx(t, "INSERT INTO codex_steers VALUES ('b','crid','t1','h','pending',NULL,'t',0,NULL);")
	ok, err := f.in.Recover(context.Background(), "b", f.queue)
	if err != nil || !ok {
		t.Fatalf("recover = %v, %v", ok, err)
	}
	if len(f.host.typed) != 0 {
		t.Fatal("recover never retypes")
	}
	if f.count("SELECT COUNT(*) FROM messages WHERE id='mq' AND turn_id='t1' AND sent_via='supplement'") != 1 ||
		f.count("SELECT COUNT(*) FROM messages WHERE role='system' AND content=?", UnknownNote) != 1 {
		t.Fatal("recorded as an unknown supplement")
	}
	noKey := f.queue
	noKey.ClientRequestID = nil
	if ok, _ := f.in.Recover(context.Background(), "b", noKey); ok {
		t.Fatal("no request id, nothing to recover")
	}
}

func TestAFailedPendingDeleteAfterNeverAppliedRetriesDeleteAndResends(t *testing.T) {
	for name, set := range map[string]func(*fakeHost){
		"never applied": func(h *fakeHost) { h.deliverErr, h.never = errors.New("refused"), true },
		"not attempted": func(h *fakeHost) {
			h.outcome = deliv.Delivered{Kind: deliv.NotAttempted, Reason: "composer_busy", Retry: true}
		},
	} {
		t.Run(name, func(t *testing.T) {
			f := newIfx(t, "")
			set(f.host)
			f.exec("CREATE TRIGGER fail_steer_delete BEFORE DELETE ON codex_steers BEGIN SELECT RAISE(ABORT, 'busy'); END")
			f.insert()
			if f.count("SELECT COUNT(*) FROM codex_steers WHERE delivery='pending'") != 1 {
				t.Fatal("pending row should still exist after failed delete")
			}
			ok, err := f.in.Recover(context.Background(), "b", f.queue)
			if err != nil || !ok {
				t.Fatalf("recover while delete still fails = %v, %v", ok, err)
			}
			if f.count("SELECT COUNT(*) FROM turns WHERE id='q1' AND status='queued'") != 1 ||
				f.count("SELECT COUNT(*) FROM messages WHERE role='system' AND content=?", UnknownNote) != 0 {
				t.Fatal("never-applied insert must not be absorbed as unknown")
			}
			f.exec("DROP TRIGGER fail_steer_delete")
			ok, err = f.in.Recover(context.Background(), "b", f.queue)
			if err != nil || ok {
				t.Fatalf("recover after db recovers = %v, %v", ok, err)
			}
			if f.count("SELECT COUNT(*) FROM codex_steers") != 0 {
				t.Fatal("pending row must be cleared before resend")
			}
			f.host.deliverErr, f.host.never = nil, false
			f.host.outcome = deliv.Delivered{Kind: deliv.Submitted}
			f.insert()
			if f.count("SELECT COUNT(*) FROM codex_steers WHERE delivery='ok'") != 1 ||
				f.count("SELECT COUNT(*) FROM turns WHERE id='q1'") != 0 ||
				f.count("SELECT COUNT(*) FROM messages WHERE role='system' AND content=?", UnknownNote) != 0 {
				t.Fatal("resent message must be absorbed as ok without unknown note")
			}
		})
	}
}

func TestCancelledContextAfterNeverAppliedStillDropsPendingLedger(t *testing.T) {
	f := newIfx(t, "")
	ctx, cancel := context.WithCancel(context.Background())
	f.host.deliverErr, f.host.never = errors.New("refused"), true
	f.host.onDeliver = cancel
	if err := f.in.Insert(ctx, f.bot, f.run, f.cur, f.queue); err != nil {
		t.Fatalf("insert = %v", err)
	}
	if f.count("SELECT COUNT(*) FROM codex_steers") != 0 {
		t.Fatal("pending ledger must be dropped even when ctx is cancelled after never-applied")
	}
}

func TestCancelledContextAfterSubmittedStillRecordsOkDelivery(t *testing.T) {
	f := newIfx(t, "")
	ctx, cancel := context.WithCancel(context.Background())
	f.host.outcome = deliv.Delivered{Kind: deliv.Submitted}
	f.host.onDeliver = cancel
	_ = f.in.Insert(ctx, f.bot, f.run, f.cur, f.queue)
	if f.count("SELECT COUNT(*) FROM codex_steers WHERE delivery='ok'") != 1 {
		t.Fatal("submitted delivery must be recorded as ok even when ctx is cancelled")
	}
	ok, err := f.in.Recover(context.Background(), "b", f.queue)
	if err != nil || !ok {
		t.Fatalf("recover = %v, %v", ok, err)
	}
	if len(f.host.typed) != 1 {
		t.Fatalf("typed %d times, want 1", len(f.host.typed))
	}
	if f.count("SELECT COUNT(*) FROM messages WHERE role='system' AND content=?", UnknownNote) != 0 {
		t.Fatal("submitted delivery must not gain an unknown note on recovery")
	}
}

func TestAResendOfTheSameRequestReturnsTheTurnItWentInto(t *testing.T) {
	f := newIfx(t, "")
	f.insert()
	out, err := f.in.AlreadyInserted(context.Background(), f.bot, "crid", "cancel the timer", nil)
	if err != nil || out == nil || out.TurnID != "t1" || out.MessageID != "mq" || out.Delivery != "ok" || out.SendNow == nil || *out.SendNow != "steered" {
		t.Fatalf("out = %+v, %v", out, err)
	}
	_, err = f.in.AlreadyInserted(context.Background(), f.bot, "crid", "other text", nil)
	var lc *ports.LcError
	if !errors.As(err, &lc) || lc.Kind != ports.LcConflict || lc.Body["reason"] != "text_mismatch" {
		t.Fatalf("different text is a 409: %v", err)
	}
	if out, _ := f.in.AlreadyInserted(context.Background(), f.bot, "other", "x", nil); out != nil {
		t.Fatal("an unknown request is not inserted")
	}
	claude := f.bot
	claude.Kind = "claude"
	if out, _ := f.in.AlreadyInserted(context.Background(), claude, "crid", "cancel the timer", nil); out != nil {
		t.Fatal("only agy")
	}
}

func TestTheTextHashBindsTheReplyQuoteCanonically(t *testing.T) {
	a := `{"quote":"q","who":"user","when":"w","message_id":"m1"}`
	b := `{"message_id":"m1","who":"user","when":"w","quote":"q"}`
	if TextHash("hi", &a) != TextHash("hi", &b) || TextHash("hi", &a) == TextHash("hi", nil) {
		t.Fatal("reply quote is part of the hash in canonical order")
	}
	bad := `not json`
	if TextHash("hi", &bad) != TextHash("hi", nil) {
		t.Fatal("an unparsable reply is no reply")
	}
}

func (f *ifx) refuse(screen string) (string, bool) {
	return f.in.RefuseBeforeTyping(context.Background(), nil, f.run, "pane-a", screen)
}

func TestTheLastCheckBeforeTypingOnlyAppliesWhileInserting(t *testing.T) {
	f := newIfx(t, "")
	if _, refused := f.refuse(draftBox); refused {
		t.Fatal("a plain delivery is not refused here")
	}
	done := f.in.begin("r", "t1")
	defer done()
	for name, c := range map[string]struct {
		set    func()
		screen string
		why    string
	}{
		"survey":     {func() {}, "How's the CLI experience so far?\n[1] Good [2] Fine [3] Bad\n[0] Skip\n? for shortcuts\n", "feedback_survey_open"},
		"shortcuts":  {func() {}, "Keyboard shortcuts\n  a\nkeyboard: esc close\n", "shortcuts_help_open"},
		"dialog":     {func() {}, "Do you trust the contents of this project?\n" + restBox, "agy_dialog"},
		"draft":      {func() {}, draftBox, "composer_not_empty"},
		"herdr busy": {func() { f.host.idle = false }, restBox, "herdr_not_idle"},
		"herdr down": {func() { f.host.idleErr = errors.New("x") }, restBox, "herdr_unreadable"},
		"statusline": {func() { f.busy.waiting = false }, restBox, "statusline_not_waiting"},
		"grew":       {func() { f.host.lastWrite = reportedAt + 1 }, restBox, "transcript_grew"},
	} {
		f.host.idle, f.host.idleErr, f.busy.waiting, f.host.lastWrite = true, nil, true, 0
		c.set()
		why, refused := f.refuse(c.screen)
		if !refused || (c.why != "" && why != c.why) {
			t.Fatalf("%s: why=%q refused=%v", name, why, refused)
		}
	}
	f.host.idle, f.host.idleErr, f.busy.waiting, f.host.lastWrite = true, nil, true, 0
	if why, refused := f.refuse(restBox); refused {
		t.Fatalf("a quiet idle prompt is typed into: %s", why)
	}
}

func TestWorkThatStartsRightBeforeTypingStopsTheInsert(t *testing.T) {
	f := newIfx(t, "")
	done := f.in.begin("r", "t1")
	defer done()
	f.in.d.OnRace = func(p, _ string) {
		if p == "agy_insert_refuse_waiting" {
			at := time.UnixMilli(reportedAt + 10).UTC().Format(time.RFC3339Nano)
			f.exec("INSERT INTO hook_events (id, bot_id, provider, source, body_json, received_at) VALUES ('h','b','agy','http',?, 't')",
				`{"received_at":"`+at+`","payload":{"hook_event_name":"PostToolUse","conversation_id":"conv-1"}}`)
		}
	}
	if why, refused := f.refuse(restBox); !refused || why != "newer_hook" {
		t.Fatalf("why=%q refused=%v", why, refused)
	}
}

func TestRefusesNamesWhyTheScreenCannotTakeTheInsert(t *testing.T) {
	f := newIfx(t, "")
	if _, refused := f.in.Refuses("r", draftBox); refused {
		t.Fatal("not inserting")
	}
	done := f.in.begin("r", "t1")
	defer done()
	for screen, want := range map[string]string{draftBox: "composer_not_empty", busyBox: "foreground_busy"} {
		if why, _ := f.in.Refuses("r", screen); why != want {
			t.Fatalf("%q: %s", screen, why)
		}
	}
	f.busy.waiting = false
	if why, _ := f.in.Refuses("r", restBox); why != "statusline_not_waiting" {
		t.Fatal(why)
	}
}

func TestNewInserterNeedsItsCollaborators(t *testing.T) {
	if _, err := NewInserter(Deps{}); err == nil {
		t.Fatal("missing deps must be refused")
	}
}
