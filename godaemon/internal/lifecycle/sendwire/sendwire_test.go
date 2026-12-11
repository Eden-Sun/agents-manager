package sendwire

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/eventbus"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/intents"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/live"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/prompt"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/queue"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports/portstest"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/testdb"
)

var testCtx = db.WithWriteTxBudget(context.TODO(), 30*time.Second)

const baseSeed = `
INSERT INTO projects (id, path, label, host, created_at) VALUES ('p','/p','p','local','t');
INSERT INTO bots (id, project_id, name, kind, hook_token, created_at) VALUES ('b','p','send-wire','claude','h1','t');
INSERT INTO conversations (id, bot_id, created_at) VALUES ('c','b','t');
INSERT INTO runs (id, bot_id, state, agent_status, pane_id, herdr_session, native_session_id, started_at) VALUES ('r','b','running','idle','pane','test','sess','2026-01-01T00:00:00.000Z');
`

type env struct {
	w     *Wiring
	store *db.CoreStore
	herdr *portstest.FakeHerdrPort
	hosts *portstest.FakeHostRuntime
	holds *intents.Holds
	ext   Ext
}

func newEnv(t *testing.T, seed string) *env {
	t.Helper()
	e, in := buildEnv(t, seed)
	w, err := Build(in)
	if err != nil {
		t.Fatal(err)
	}
	e.w = w
	return e
}

func buildEnv(t *testing.T, seed string) (*env, Env) {
	t.Helper()
	store, _ := testdb.ShadowStore(t, baseSeed+seed)
	log := portstest.NewCallLog()
	e := &env{store: store, herdr: portstest.NewFakeHerdrPort(log), hosts: portstest.NewFakeHostRuntime(log), holds: intents.NewHolds()}
	fence := ports.HostFence{HostID: "local", Generation: 1}
	e.hosts.SetFence("local", fence)
	e.hosts.SetConnected(fence, "test", true)
	rt := &ports.RuntimeSet{
		Mode: ports.ModeReplay, DBContext: portstest.NewFakeDBContext(nil), Clock: portstest.NewFakeClock(1_700_000_000_000),
		BotLock: portstest.NewFakeBotLock(), EventSink: portstest.NewFakeEventSink(log), TurnEvents: portstest.NewFakeTurnEvents(log),
		HostRuntime: e.hosts, HerdrPort: e.herdr, LocalFS: portstest.NewFakeLocalFS(log), BgTasks: &portstest.FakeBgTasks{},
		RuntimeMeta: portstest.NewFakeRuntimeMeta(t.TempDir()), Maintenance: &portstest.FakeMaintenancePort{}, SystemMessages: portstest.NewFakeSystemMessageWriter(log),
	}
	return e, Env{RT: rt, Store: store, BootID: "boot", Events: eventbus.NewBus(), Holds: e.holds, Ext: func() Ext { return e.ext }, Fast: true}
}

func (e *env) count(t *testing.T, q string) int64 {
	t.Helper()
	var n int64
	if err := e.store.Read(func(c db.CoreConn) error {
		rows, err := c.QueryContext(testCtx, q)
		if err != nil {
			return err
		}
		defer rows.Close()
		if rows.Next() {
			if err := rows.Scan(&n); err != nil {
				return err
			}
		}
		return rows.Err()
	}); err != nil {
		t.Fatal(err)
	}
	return n
}

func (e *env) typed() int {
	n := 0
	for _, c := range e.herdr.CallsSnapshot() {
		switch c.Method {
		case "pane.send_text", "pane.send_keys", "agent.send_keys", "agent.prompt", "pane.shell":
			n++
		}
	}
	return n
}

func (e *env) run(t *testing.T) db.Run {
	t.Helper()
	var run *db.Run
	if err := e.store.Read(func(c db.CoreConn) (err error) {
		run, err = db.ActiveRun(testCtx, c, "b")
		return err
	}); err != nil || run == nil {
		t.Fatal("no active run", err)
	}
	return *run
}

func turnKind(err error) ports.TurnErrorKind {
	var te *ports.TurnError
	if !errors.As(err, &te) {
		return ""
	}
	return te.Kind
}

func TestSQLMatchesTheRustSource(t *testing.T) {
	t.Parallel()
	for rel, sqls := range map[string][]string{
		"../../../../crates/am-lifecycle/src/handoff.rs": {HandedOffSQL},
		"../../../../crates/am-base/src/db.rs":           {PaneTypedSQL, SetPaneTypedSQL},
	} {
		src, err := os.ReadFile(rel)
		if err != nil {
			t.Fatal(err)
		}
		for _, sql := range sqls {
			if !strings.Contains(string(src), sql) {
				t.Fatalf("SQL 與 Rust 原始碼不一致：%q", sql)
			}
		}
	}
}

func TestBuildRefusesMissingFoundationsAndLeavesNoNilService(t *testing.T) {
	t.Parallel()
	if _, err := Build(Env{}); err == nil {
		t.Fatal("empty env must be refused")
	}
	e := newEnv(t, "")
	w := e.w
	for name, v := range map[string]any{
		"Late": w.Late, "Owed": w.Owed, "Held": w.Held, "AgyInsert": w.AgyInsert, "Queue": w.Queue, "Panes": w.Panes, "Prompts": w.Prompts,
		"Resume": w.Resume, "Guards": w.Guards, "Nudger": w.Nudger, "LiveWindows": w.LiveWindows, "Slash": w.Slash, "Busy": w.Busy,
		"Steerer": w.Steerer, "Orchestrator": w.Orchestrator, "Windows": w.Windows, "Cache": w.Cache, "KeepWarm": w.KeepWarm, "Runner": w.Runner,
		"TurnControl": w.TurnControl, "TurnClose": w.TurnClose, "Status": w.Status, "SendNow.Services": w.SendNow.Services,
		"Delivery.Guard": w.Delivery.Guard, "Delivery.Host": w.Delivery.Host,
	} {
		if v == nil {
			t.Fatalf("%s is nil", name)
		}
	}
	if len(w.Missing()) == 0 {
		t.Fatal("an empty Ext must list its unwired collaborators")
	}
}

func TestKeepWarmTurnControlRechecksTheRunUnderTheBotLock(t *testing.T) {
	t.Parallel()
	e := newEnv(t, "UPDATE runs SET state='exited', ended_at='2026-01-01T00:00:01.000Z' WHERE id='r';"+
		"INSERT INTO runs (id, bot_id, state, agent_status, pane_id, herdr_session, started_at) VALUES ('rb','b','running','idle','pane','test','2026-01-01T00:00:02.000Z');")
	e.ext.ResumeGate = func(context.Context, db.Bot, db.Run, string) (string, time.Duration, bool) { return "", 0, false }
	crid, old := "keep-warm:anchor-a", ports.RunID("r")
	_, err := e.w.TurnControl.SendPrompt(testCtx, ports.PromptRequest{BotID: "b", Text: "any updates", ClientRequestID: &crid, ExpectedRunID: &old})
	if turnKind(err) != ports.TurnBusy || !strings.Contains(err.Error(), "superseded_run") {
		t.Fatalf("want busy superseded_run, got %v", err)
	}
	if err := e.w.TurnControl.CompactBot(testCtx, "b", &old); turnKind(err) != ports.TurnBusy {
		t.Fatalf("compact on a superseded run must be busy, got %v", err)
	}
	if n := e.count(t, "SELECT COUNT(*) FROM turns"); n != 0 {
		t.Fatalf("no turn may be written, got %d", n)
	}
	if e.typed() != 0 {
		t.Fatalf("nothing may reach the pane: %+v", e.herdr.CallsSnapshot())
	}
}

func TestKeepWarmTurnControlRefusesWhenATurnIsAlreadyInFlight(t *testing.T) {
	t.Parallel()
	e := newEnv(t, "INSERT INTO turns (id, conversation_id, run_id, origin, status, delivery, created_at) VALUES ('busy','c','r','web','in_flight','ok','2026-01-01T00:00:00.000Z');")
	e.ext.ResumeGate = func(context.Context, db.Bot, db.Run, string) (string, time.Duration, bool) { return "", 0, false }
	crid, run := "keep-warm:anchor-b", ports.RunID("r")
	_, err := e.w.TurnControl.SendPrompt(testCtx, ports.PromptRequest{BotID: "b", Text: "any updates", ClientRequestID: &crid, ExpectedRunID: &run})
	if turnKind(err) != ports.TurnBusy {
		t.Fatalf("want busy, got %v", err)
	}
	var lc *ports.LcError
	if !errors.As(err, &lc) || lc.Body["turn_id"] != "busy" {
		t.Fatalf("busy must come from the in-flight turn itself, got %v", err)
	}
	if n := e.count(t, "SELECT COUNT(*) FROM turns"); n != 1 || e.typed() != 0 {
		t.Fatalf("turns=%d typed=%d", n, e.typed())
	}
}

func TestFinalAgentPromptGuardIsTheLastGateBeforeTyping(t *testing.T) {
	t.Parallel()
	e := newEnv(t, "")
	run := e.run(t)
	client, err := e.w.clientForRun(testCtx, run)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := e.w.Delivery.Guard.(promptGuard); !ok {
		t.Fatalf("delivery guard is %T", e.w.Delivery.Guard)
	}
	if err := e.store.Write(testCtx, func(c db.CoreConn) error {
		_, err := c.ExecContext(testCtx, "UPDATE runs SET pane_id='other' WHERE id='r'")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	reason, refused := e.w.Delivery.Guard.FinalAgentPromptGuard(testCtx, client, run, db.Bot{ID: "b", Kind: "claude"}, "pane")
	if !refused || reason != "run_changed" {
		t.Fatalf("want run_changed refusal, got %q %v", reason, refused)
	}
	e.hosts.SetFence("local", ports.HostFence{HostID: "local", Generation: 2})
	reason, refused = e.w.Delivery.Guard.FinalAgentPromptGuard(testCtx, client, run, db.Bot{ID: "b", Kind: "claude"}, "pane")
	if !refused || reason != "host_changed" {
		t.Fatalf("want host_changed refusal, got %q %v", reason, refused)
	}
	if e.typed() != 0 {
		t.Fatalf("the guard must not type: %+v", e.herdr.CallsSnapshot())
	}
}

func TestOwedSixItemsStayConservativeUntilTheirOwnersAreWired(t *testing.T) {
	t.Parallel()
	e := newEnv(t, "")
	run := e.run(t)
	g, h, q := queueGates{e.w}, runHooks{e.w}, quotaHold{e.w}
	if e.w.Owed == nil || e.w.Queue == nil {
		t.Fatal("owed and queue must be built")
	}
	if wait := g.ResumeGate(testCtx, db.Bot{ID: "b"}, run, "c"); !wait.Waiting || wait.Left <= 0 {
		t.Fatalf("an unwired resume gate must hold: %+v", wait)
	}
	if _, err := g.RelayQueueDenial(testCtx, "t"); err == nil {
		t.Fatal("an unwired relay denial must fail closed")
	}
	if !g.AgyHoldsBusy("r", "t") {
		t.Fatal("an unwired agy busy tracker must hold")
	}
	if (afterDelivery{e.w}).MarkComposerWarning("r") {
		t.Fatal("an unwired composer warning must not claim it was marked")
	}
	if h.RestartInProgress("b") {
		t.Fatal("no restart is in progress")
	}
	hold := e.holds.Begin("b")
	if !h.RestartInProgress("b") {
		t.Fatal("the shared intent holds must be consulted")
	}
	hold.Release()
	if q.LimitClearedSince(testCtx, db.Bot{ID: "b"}, time.Now()) {
		t.Fatal("an unknown limit state must stay held")
	}
	e.ext.Quota.LimitClearedSince = func(context.Context, db.Bot, time.Time) (bool, error) { return true, errors.New("db down") }
	if q.LimitClearedSince(testCtx, db.Bot{ID: "b"}, time.Now()) {
		t.Fatal("a failed limit lookup must stay held")
	}
	e.ext.ResumeGate = func(context.Context, db.Bot, db.Run, string) (string, time.Duration, bool) { return "", 0, false }
	if wait := g.ResumeGate(testCtx, db.Bot{ID: "b"}, run, "c"); wait.Waiting {
		t.Fatal("a wired resume gate decides")
	}
	if g.ClaudeWorkingReport(testCtx, run) != queue.ClaudeUnknown {
		t.Fatal("no receipt tracker means unknown")
	}
}

func TestTurnErrorFollowsTheRustMapping(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		err  error
		want ports.TurnErrorKind
	}{
		{&ports.LcError{Kind: ports.LcNotFound, Message: "bot"}, ports.TurnBotNotFound},
		{&ports.LcError{Kind: ports.LcNotFound, Message: "project"}, ports.TurnFailed},
		{ports.NewLcConflict("turn_in_flight", nil), ports.TurnBusy},
		{&ports.LcError{Kind: ports.LcUpstream, Message: "x"}, ports.TurnUnavailable},
		{&ports.LcError{Kind: ports.LcUnavailable, Message: "x"}, ports.TurnUnavailable},
		{&ports.LcError{Kind: ports.LcBad, Message: "x"}, ports.TurnInvalidRequest},
		{&ports.LcError{Kind: ports.LcForbidden, Message: "x"}, ports.TurnInvalidRequest},
	} {
		if got := turnKind(turnError("b", c.err)); got != c.want {
			t.Fatalf("%v: got %s want %s", c.err, got, c.want)
		}
	}
	if turnError("b", nil) != nil {
		t.Fatal("nil stays nil")
	}
}

func TestClientForRunRefusesAHandedOffProjectAndAStaleHost(t *testing.T) {
	t.Parallel()
	e := newEnv(t, "")
	run := e.run(t)
	if _, err := e.w.clientForRun(testCtx, run); err != nil {
		t.Fatal(err)
	}
	e.hosts.SetConnected(ports.HostFence{HostID: "local", Generation: 1}, "test", false)
	if _, err := e.w.clientForRun(testCtx, run); err == nil {
		t.Fatal("a disconnected session must be refused")
	}
	if err := e.store.Write(testCtx, func(c db.CoreConn) error {
		_, err := c.ExecContext(testCtx, "UPDATE projects SET handed_off_to='other-daemon' WHERE id='p'")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	var lc *ports.LcError
	if err := e.w.RefuseHandedOff(testCtx, "b"); !errors.As(err, &lc) {
		t.Fatalf("a handed-off project must be refused, got %v", err)
	}
}

func TestTurnCloseServicesFailClosedWithoutTheirOwners(t *testing.T) {
	t.Parallel()
	e := newEnv(t, "")
	fence, err := e.w.TurnClose.TurnCloseFence(testCtx, "b")
	if err != nil || fence == nil || fence.Generation != 1 {
		t.Fatalf("fence=%v err=%v", fence, err)
	}
	if e.w.TurnClose.TurnCloseClearLimit(testCtx, "b") == nil || e.w.TurnClose.TurnCloseOK(testCtx, "b", fence) == nil {
		t.Fatal("unwired turn-close hooks must report an error")
	}
	called := ""
	e.ext.TurnClose.ClearLimit = func(_ context.Context, bot ports.BotID) error { called = bot; return nil }
	if err := e.w.TurnClose.TurnCloseClearLimit(testCtx, "b"); err != nil || called != "b" {
		t.Fatalf("called=%q err=%v", called, err)
	}
}

func TestLoopsStopWithTheirContextAndRecoverStepsKeepThePlanOrder(t *testing.T) {
	t.Parallel()
	e := newEnv(t, "")
	ctx, cancel := context.WithCancel(testCtx)
	done := make(chan string, 1)
	loops := e.w.Loops()
	for _, l := range loops {
		go func() { l.Run(ctx); done <- l.Name }()
	}
	cancel()
	for range loops {
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Fatal("a loop did not stop with its context")
		}
	}
	want := map[string]int{"recover_live_apply_debts": 30, "keepwarm rearm_windows": 70, "lateproof recover": 110, "queue rearm_retries": 115}
	steps := e.w.RecoverSteps()
	if len(steps) != len(want) {
		t.Fatalf("steps=%d", len(steps))
	}
	for _, s := range steps {
		if want[s.Name] != s.Order {
			t.Fatalf("%s order %d", s.Name, s.Order)
		}
	}
}

func TestQueuedTurnWakeIsRearmedAfterRestart(t *testing.T) {
	t.Parallel()
	e := newEnv(t, "INSERT INTO turns (id, conversation_id, origin, status, delivery, created_at) VALUES ('q','c','web','queued','pending','2026-01-01T00:00:00.000Z');")
	pending, err := e.w.Queue.PendingRetries(testCtx)
	if err != nil || len(pending) != 1 || pending[0].Bot != "b" {
		t.Fatalf("the queued turn must be found after a restart: %+v %v", pending, err)
	}
	ran := false
	for _, s := range e.w.RecoverSteps() {
		if s.Name != "queue rearm_retries" {
			continue
		}
		ran = true
		if err := s.Run(testCtx); err != nil {
			t.Fatal(err)
		}
	}
	if !ran {
		t.Fatal("the recover steps must re-arm the queue")
	}
}

func TestAMissingResumeGateRefusesEveryPromptBeforeAnyWrite(t *testing.T) {
	t.Parallel()
	e := newEnv(t, "")
	messages, turns := e.count(t, "SELECT COUNT(*) FROM messages"), e.count(t, "SELECT COUNT(*) FROM turns")
	o := e.w.Orchestrator
	for name, send := range map[string]func() error{
		"plain": func() error { _, err := o.Prompt(testCtx, "b", "hi", "keep-warm:plain"); return err },
		"queue_if_busy_awaits_idle": func() error {
			_, err := o.PromptFromAPIQueueIfBusy(testCtx, "b", "hi", "keep-warm:api", nil, prompt.RelaySrc{}, false, nil)
			return err
		},
		"relayed_queueable": func() error {
			from := "other"
			_, err := o.PromptRelayedQueueable(testCtx, "b", "hi", "keep-warm:relay", &from, ports.QueueClassDaemonNotice)
			return err
		},
	} {
		err := send()
		var lc *ports.LcError
		if !errors.As(err, &lc) || lc.Kind != ports.LcUpstream || !strings.Contains(lc.Message, "resume gate") {
			t.Fatalf("%s: want the resume gate reported unwired, got %v", name, err)
		}
	}
	if m, n := e.count(t, "SELECT COUNT(*) FROM messages"), e.count(t, "SELECT COUNT(*) FROM turns"); m != messages || n != turns {
		t.Fatalf("messages %d→%d turns %d→%d", messages, m, turns, n)
	}
	if e.typed() != 0 {
		t.Fatalf("nothing may reach the pane: %+v", e.herdr.CallsSnapshot())
	}
}

func TestAMissingStartServiceNeverReportsAStart(t *testing.T) {
	t.Parallel()
	e := newEnv(t, "")
	run, err := e.w.TurnControl.StartBot(testCtx, "b")
	if run != "" || turnKind(err) == "" || !strings.Contains(err.Error(), "start service") {
		t.Fatalf("run=%q err=%v", run, err)
	}
	e.ext.StartBot = func(context.Context, ports.BotID) (ports.RunID, error) { return "r-new", nil }
	if run, err := e.w.TurnControl.StartBot(testCtx, "b"); run != "r-new" || err != nil {
		t.Fatalf("a wired start is passed through: %q %v", run, err)
	}
}

func TestAMissingStopServiceRefusesAQueueableRelayBeforeAnyWrite(t *testing.T) {
	t.Parallel()
	e := newEnv(t, "")
	e.ext.ResumeGate = func(context.Context, db.Bot, db.Run, string) (string, time.Duration, bool) { return "", 0, false }
	turns := e.count(t, "SELECT COUNT(*) FROM turns")
	from := "other"
	_, err := e.w.Orchestrator.PromptRelayedQueueable(testCtx, "b", "hi", "keep-warm:grace", &from, ports.QueueClassDaemonNotice)
	var lc *ports.LcError
	if !errors.As(err, &lc) || lc.Kind != ports.LcUpstream || !strings.Contains(lc.Message, "stop service") {
		t.Fatalf("want the stop service reported unwired, got %v", err)
	}
	if n := e.count(t, "SELECT COUNT(*) FROM turns"); n != turns || e.typed() != 0 {
		t.Fatalf("turns %d→%d typed %d", turns, n, e.typed())
	}
}

const inFlightSeed = "INSERT INTO turns (id, conversation_id, run_id, origin, status, delivery, created_at) VALUES ('busy','c','r','web','in_flight','ok','2026-01-01T00:00:00.000Z');"

func (e *env) rows(t *testing.T) [3]int64 {
	t.Helper()
	return [3]int64{e.count(t, "SELECT COUNT(*) FROM turns"), e.count(t, "SELECT COUNT(*) FROM messages"), e.count(t, "SELECT COUNT(*) FROM conversations")}
}

func wantUnwired(t *testing.T, name string, err error, what string) {
	t.Helper()
	var lc *ports.LcError
	if !errors.As(err, &lc) || lc.Kind != ports.LcUpstream || !strings.Contains(lc.Message, what) {
		t.Fatalf("%s: want %s reported unwired, got %v", name, what, err)
	}
}

func queueables(o *prompt.Orchestrator, bot string) map[string]func() error {
	return map[string]func() error{
		"api_queue": func() error {
			_, err := o.PromptFromAPIQueueIfBusy(testCtx, bot, "hi", "keep-warm:api-q", nil, prompt.RelaySrc{}, false, nil)
			return err
		},
		"relay_queue": func() error {
			from := "other"
			_, err := o.PromptRelayedQueueable(testCtx, bot, "hi", "keep-warm:relay-q", &from, ports.QueueClassDaemonNotice)
			return err
		},
	}
}

func TestMissingGatesAreCheckedBeforeTheInFlightQueueBranch(t *testing.T) {
	t.Parallel()
	e := newEnv(t, inFlightSeed)
	before := e.rows(t)
	for name, send := range queueables(e.w.Orchestrator, "b") {
		wantUnwired(t, name, send(), "resume gate")
	}
	e.ext.ResumeGate = func(context.Context, db.Bot, db.Run, string) (string, time.Duration, bool) { return "", 0, false }
	from := "other"
	_, err := e.w.Orchestrator.PromptRelayedQueueable(testCtx, "b", "hi", "keep-warm:relay-stop", &from, ports.QueueClassDaemonNotice)
	wantUnwired(t, "relay_queue without stop", err, "stop service")
	if after := e.rows(t); after != before || e.typed() != 0 {
		t.Fatalf("turns/messages/conversations %v→%v typed %d", before, after, e.typed())
	}
}

func TestAMissingGateIsReportedBeforeAFirstPromptCreatesTheConversation(t *testing.T) {
	t.Parallel()
	e := newEnv(t, "DELETE FROM conversations;")
	before := e.rows(t)
	if before[2] != 0 {
		t.Fatalf("seed must leave no conversation: %v", before)
	}
	o := e.w.Orchestrator
	_, err := o.Prompt(testCtx, "b", "hi", "keep-warm:first")
	wantUnwired(t, "plain", err, "resume gate")
	for name, send := range queueables(o, "b") {
		wantUnwired(t, name, send(), "resume gate")
	}
	_, err = e.w.DraftSubmit.Submit(testCtx, "b", "tok", "keep-warm:draft")
	wantUnwired(t, "submit_draft", err, "resume gate")
	if after := e.rows(t); after != before || e.typed() != 0 {
		t.Fatalf("turns/messages/conversations %v→%v typed %d", before, after, e.typed())
	}
}

func TestLiveSettingsUseTheRealDebtAndDeferredServices(t *testing.T) {
	t.Parallel()
	e := newEnv(t, "")
	if e.w.LiveDebt == nil || e.w.Deferred == nil {
		t.Fatal("live debt and deferred live must be built")
	}
	if _, err := (codexLive{e.w}).Apply(testCtx, nil, "pane", live.Settings{}, nil, nil, "", ""); err == nil {
		t.Fatal("a client that the send wiring did not build must be refused")
	}
	if got := (codexLive{e.w}).ModelDefaultEffort(testCtx, db.Bot{ID: "b"}, nil); got != "" {
		t.Fatalf("no model list means no default effort, got %q", got)
	}
	out := e.w.Slash.ApplyLiveSettingWithRevision(testCtx, "b", []string{"fast"}, "base", "next")
	if out.Kind != prompt.LiveFailed {
		t.Fatalf("a claude bot has no live fast switch here: %+v", out)
	}
	if e.typed() != 0 {
		t.Fatalf("nothing may be typed: %+v", e.herdr.CallsSnapshot())
	}
}

func TestBootVersionReadIsJoinedAndOnlyForCodex(t *testing.T) {
	t.Parallel()
	e := newEnv(t, "UPDATE bots SET kind='codex' WHERE id='b';")
	tasks := e.w.env.RT.BgTasks
	e.w.SpawnBootVersionRead(testCtx, nil, "claude", "b", "r", "pane")
	tasks.Wait()
	if n := len(e.herdr.CallsSnapshot()); n != 0 {
		t.Fatalf("a non-codex run must not be read: %d", n)
	}
	e.herdr.SetScreen("pane", ">_ OpenAI Codex (v0.200.0)\n")
	e.w.SpawnBootVersionRead(testCtx, nil, "codex", "b", "r", "pane")
	tasks.Wait()
	if n := e.count(t, "SELECT COUNT(*) FROM runs WHERE id='r' AND cli_version = '0.200.0'"); n != 1 {
		t.Fatal("the boot screen version must be recorded on the run")
	}
	stale := ports.HostFence{HostID: "local", Generation: 9}
	if err := e.store.Write(testCtx, func(c db.CoreConn) error {
		_, err := c.ExecContext(testCtx, "UPDATE runs SET cli_version = NULL WHERE id='r'")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	e.w.SpawnBootVersionRead(testCtx, &stale, "codex", "b", "r", "pane")
	tasks.Wait()
	if n := e.count(t, "SELECT COUNT(*) FROM runs WHERE id='r' AND cli_version IS NULL"); n != 1 {
		t.Fatal("a superseded host fence must not record anything")
	}
}
