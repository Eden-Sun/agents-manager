package prompt

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/appstate"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/herdr"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/kinds"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/delivery"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/queue"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/stop"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

type window struct {
	held       *ports.WindowHeld
	unreadable *ports.WindowUnreadable
}

type orchFakes struct {
	mu           sync.Mutex
	calls        []string
	windows      []window
	result       delivery.Delivered
	resultErr    error
	onExecute    func()
	executeFn    func(context.Context, Client, string) (delivery.Delivered, error)
	bindErr      error
	apiOut       ports.PromptOut
	apiErr       error
	share        *string
	ingested     []string
	flushes      []string
	lateProof    []string
	armed        []string
	resumeWait   time.Duration
	graceWait    time.Duration
	sendNow      queue.SendNowOutcome
	steerOut     ports.PromptOut
	codexOn      bool
	codexVersion *string
	settleErr    error
}

func (f *orchFakes) note(s string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, s)
}

func (f *orchFakes) called(prefix string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, c := range f.calls {
		if strings.HasPrefix(c, prefix) {
			n++
		}
	}
	return n
}

func (f *orchFakes) PortMode() ports.Mode { return ports.ModeReplay }
func (f *orchFakes) WindowHeld(context.Context) (*ports.WindowHeld, *ports.WindowUnreadable, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.windows) == 0 {
		return nil, nil, nil
	}
	w := f.windows[0]
	if len(f.windows) > 1 {
		f.windows = f.windows[1:]
	}
	return w.held, w.unreadable, nil
}
func (f *orchFakes) SettleLocked(context.Context, ports.BotID, stop.Evidence) error {
	f.note("interrupt.settle")
	return f.settleErr
}
func (f *orchFakes) APINativePromptTTL(_ context.Context, _ ports.BotID, text, crid string, ttl int64, _ []string, _ *string) (ports.PromptOut, error) {
	f.note("api|" + text + "|" + crid)
	return f.apiOut, f.apiErr
}
func (f *orchFakes) IngestUserPrompt(_ context.Context, relay RelaySrc, _ ports.BotID, msgID, turnID, text string) {
	from := ""
	if relay.From != nil {
		from = *relay.From
	}
	f.ingested = append(f.ingested, msgID+"|"+from+"|"+string(relay.QueueClass))
}
func (f *orchFakes) ResolveShareToken(context.Context, string) (*string, error) { return f.share, nil }
func (f *orchFakes) TouchShare(context.Context, ports.BotID)                    { f.note("share.touch") }
func (f *orchFakes) RefuseHandedOff(context.Context, ports.BotID) error         { return nil }
func (f *orchFakes) IdleSleepWakeLocked(context.Context, ports.BotID, string) error {
	f.note("wake")
	return nil
}
func (f *orchFakes) Resolve(_ context.Context, _ ports.BotID, ids []string) ([]Attachment, error) {
	out := make([]Attachment, 0, len(ids))
	for _, id := range ids {
		out = append(out, Attachment{ID: id, Path: "/tmp/" + id + ".png"})
	}
	return out, nil
}
func (f *orchFakes) Bind(context.Context, string, []Attachment) error { return f.bindErr }
func (f *orchFakes) DeliverText(text string, files []Attachment) string {
	for _, a := range files {
		text += " " + a.Path
	}
	return text
}
func (f *orchFakes) Compose(text string, _ *string) string { return text }
func (f *orchFakes) AlreadyInserted(context.Context, db.Bot, string, string, *string) (*ports.PromptOut, error) {
	return nil, nil
}
func (f *orchFakes) NotePrompt(context.Context, ports.BotID, string) {}
func (f *orchFakes) RefuseIfSlotTaken(context.Context, string, ports.QueueClass) error {
	return nil
}
func (f *orchFakes) QueueAwaitingIdle(_ context.Context, _ string, _ ports.BotID, _, _, crid string, _ RelaySrc, _ []Attachment) (ports.PromptOut, error) {
	f.note("busy.queue|" + crid)
	return ports.PromptOut{TurnID: "q-" + crid, Delivery: "queued"}, nil
}
func (f *orchFakes) ScheduleFlushQueued(ports.BotID) { f.flushes = append(f.flushes, "queued") }
func (f *orchFakes) ScheduleFlushRetry(_ ports.BotID, after time.Duration) {
	f.flushes = append(f.flushes, "retry:"+after.String())
}
func (f *orchFakes) CodexInstantInterrupt(context.Context) bool         { return f.codexOn }
func (f *orchFakes) AgySendNowSteer(context.Context) bool               { return false }
func (f *orchFakes) CodexRunningVersion(db.Run) *string                 { return f.codexVersion }
func (f *orchFakes) Restore(context.Context, db.Run) error              { return nil }
func (f *orchFakes) WaitingOnBackground(ports.RunID, ports.TurnID) bool { return false }
func (f *orchFakes) Check(context.Context, db.Bot, db.Run, string) (string, time.Duration, bool) {
	return "sess-expected", f.resumeWait, f.resumeWait > 0
}
func (f *orchFakes) Hold(context.Context, db.Bot, db.Run, string) (time.Duration, bool) {
	return f.graceWait, f.graceWait > 0
}
func (f *orchFakes) Wired() error { return nil }
func (f *orchFakes) Clear(context.Context, Client, db.Run, db.Bot, string, bool) error {
	f.note("draft.clear")
	return nil
}
func (f *orchFakes) WithDraft(_ context.Context, _ Client, _ db.Run, _ db.Bot, err error) error {
	return err
}
func (f *orchFakes) Steer(_ context.Context, _ ports.BotLockGuard, _ Client, _ db.Run, _ db.Bot, _ db.Turn, _, _, crid string, _ queue.Mode, _ []Attachment, _ RelaySrc, _ string) (ports.PromptOut, error) {
	f.note("steer|" + crid)
	return f.steerOut, nil
}
func (f *orchFakes) PlanDelivery(context.Context, Client, db.Run, db.Bot, string, bool) (delivery.Plan, *delivery.Delivered, error) {
	f.note("plan")
	return delivery.Plan{}, nil, nil
}
func (f *orchFakes) ExecuteDelivery(ctx context.Context, c Client, _ db.Run, _ db.Bot, deliver string, _ delivery.Plan) (delivery.Delivered, error) {
	f.note("execute|" + deliver)
	if f.executeFn != nil {
		return f.executeFn(ctx, c, deliver)
	}
	if f.onExecute != nil {
		f.onExecute()
	}
	return f.result, f.resultErr
}
func (f *orchFakes) Deliver(_ context.Context, _ ports.BotLockGuard, _ queue.RunClient, _ db.Run, _ db.Bot, text string, _ queue.Plan, old db.Turn, newTurn ports.TurnID) (queue.SendNowOutcome, error) {
	f.note("sendnow|" + old.ID + "|" + string(newTurn))
	return f.sendNow, nil
}
func (f *orchFakes) ArmStall(context.Context, ports.RunID, ports.BotID, ports.TurnID) {
	f.armed = append(f.armed, "stall")
}
func (f *orchFakes) ArmProgress(context.Context, ports.RunID, ports.BotID, ports.TurnID) {
	f.armed = append(f.armed, "progress")
}
func (f *orchFakes) ArmLateProof(_ context.Context, _ ports.RunID, _ ports.BotID, turn ports.TurnID) {
	f.lateProof = append(f.lateProof, string(turn))
}

type orchEnv struct {
	store  *db.CoreStore
	path   string
	client *fakeClient
	runs   *fakeRuns
	sf     *storeFakes
	f      *orchFakes
	o      *Orchestrator
}

const codexIdleScreen = "• Done.\n\n› \n  gpt-5 · ~/project\n"

func newOrchEnv(t *testing.T, kind string, seed ...string) *orchEnv {
	t.Helper()
	store, path := shadowStore(t, baseSeed+"UPDATE bots SET kind='"+kind+"' WHERE id='b';"+
		"INSERT INTO runs (id, bot_id, state, agent_status, pane_id, herdr_session, native_session_id, started_at) VALUES ('r','b','running','idle','pane','test','sess','2026-01-01T00:00:00.000Z');"+
		strings.Join(seed, ""))
	client := &fakeClient{fence: ports.HostFence{HostID: "local"}, screen: codexIdleScreen,
		agent: &herdr.AgentInfo{PaneID: "pane", AgentSession: []byte(`{"kind":"id","value":"sess"}`)}}
	runs := &fakeRuns{client: client}
	gf := &guardFakes{store: store, pickerOK: true}
	g, err := NewGuards(GuardDeps{Store: store, Clock: &autoClock{}, Hosts: &fakeHosts{}, Runs: runs, Resume: gf, Notes: gf, DangerousRm: gf,
		Agy: gf, Grok: gf, CwdPrompt: gf, Codex: gf, Composer: gf, Fast: true})
	if err != nil {
		t.Fatal(err)
	}
	sf := &storeFakes{replacedIn: store}
	p, err := NewPrompts(StoreDeps{Store: store, Clock: &autoClock{}, Tasks: sf, Emit: sf, Turns: sf, Owed: sf, Images: sf, Fast: true, KeepsQueued: neverKept})
	if err != nil {
		t.Fatal(err)
	}
	v := "0.200.0"
	f := &orchFakes{result: delivery.Delivered{Kind: delivery.Submitted}, codexVersion: &v}
	o, err := NewOrchestrator(OrchestratorDeps{Store: store, Locks: appstate.NewBotLocks(), Runs: runs, Prompts: p, Guards: g, Resume: gf,
		Maintenance: f, Owed: sf, Interrupt: f, API: f, Ledger: f, Shares: f, Handoffs: f, Wake: f, Attach: f, Reply: f, AgyInsert: f,
		KeepWarm: f, Busy: f, Flush: f, SendNowCfg: f, AgyBusy: f, ResumeGate: f, Grace: f, Draft: f, Steer: f, Delivery: f, SendNow: f,
		Watch: f, Images: sf})
	if err != nil {
		t.Fatal(err)
	}
	return &orchEnv{store: store, path: path, client: client, runs: runs, sf: sf, f: f, o: o}
}

func (e *orchEnv) turns(t *testing.T) int64 {
	return scalarInt(t, e.store, "SELECT COUNT(*) FROM turns WHERE conversation_id='c'")
}

func (e *orchEnv) noDelivery(t *testing.T) {
	t.Helper()
	eq(t, e.f.called("execute")+e.f.called("sendnow")+e.f.called("steer"), 0, e.f.calls)
	eq(t, len(e.client.texts)+e.client.keyCount(), 0, e.client.texts)
}

func (e *orchEnv) busy(t *testing.T) {
	exec(t, e.store, "INSERT INTO turns (id, conversation_id, run_id, origin, status, delivery, created_at) VALUES ('busy','c','r','web','in_flight','ok','2026-01-01T00:00:00.000Z')")
}

func lcKind(err error) ports.LcErrorKind {
	var lc *ports.LcError
	if !errors.As(err, &lc) {
		return ""
	}
	return lc.Kind
}

func bg() context.Context { return testCtx }

func TestDirectPromptWaitsForFreshIdleAfterAnUnconfirmedStop(t *testing.T) {
	t.Parallel()
	e := newOrchEnv(t, "claude",
		"INSERT INTO turns (id, conversation_id, run_id, origin, status, delivery, stop_reason, created_at, completed_at) VALUES ('stop1','c','r','web','failed','ok','run stopped by user','2026-01-01T00:00:00.000Z','2026-01-01T01:00:00.000Z');"+
			"UPDATE runs SET agent_status_since='2026-01-01T00:30:00.000Z' WHERE id='r';")
	e.client.setScreen("❯ \n")
	e.client.mu.Lock()
	e.client.agent.AgentStatus = herdr.StatusWorking
	e.client.mu.Unlock()
	_, err := e.o.Prompt(bg(), "b", "must not be typed into a working agent", "f035-direct-1")
	eq(t, conflictReason(t, err), "stop_unconfirmed")
	e.noDelivery(t)
	e.client.mu.Lock()
	e.client.agent.AgentStatus = herdr.StatusIdle
	e.client.mu.Unlock()
	if _, err := e.o.Prompt(bg(), "b", "hello after idle", "f035-direct-2"); err != nil {
		t.Fatalf("live idle evidence must release a direct prompt with no hook: %v", err)
	}
}

func TestXreviewPromptRefusesALiveBotAfterItsProjectIsDeleted(t *testing.T) {
	t.Parallel()
	e := newOrchEnv(t, "codex", "UPDATE projects SET deleted_at='2026-01-02T00:00:00.000Z' WHERE id='p';")
	_, err := e.o.Prompt(bg(), "b", "must not reach the old pane", "xreview-project-deleted")
	var lc *ports.LcError
	eq(t, errors.As(err, &lc) && lc.Kind == ports.LcNotFound && lc.Message == "project", true, err)
	eq(t, e.turns(t), int64(0))
	e.noDelivery(t)
}

func TestPromptExpectRunRefusesADifferentActiveRun(t *testing.T) {
	t.Parallel()
	e := newOrchEnv(t, "claude", "UPDATE runs SET state='exited', ended_at='2026-01-01T00:00:01.000Z' WHERE id='r';"+
		"INSERT INTO runs (id, bot_id, state, agent_status, pane_id, herdr_session, started_at) VALUES ('rb','b','running','idle','pane','test','2026-01-01T00:00:02.000Z');")
	_, err := e.o.PromptExpectRun(bg(), "b", "any updates", "keep-warm:anchor-a", "r")
	eq(t, conflictReason(t, err), "superseded_run")
	b := lcBody(t, err)
	eq(t, b["expected_run_id"].(string)+"|"+b["run_id"].(string), "r|rb")
	eq(t, e.turns(t), int64(0))
	eq(t, scalarInt(t, e.store, "SELECT COUNT(*) FROM messages WHERE conversation_id='c' AND role='user'"), int64(0))
	e.noDelivery(t)
}

func TestPromptExpectRunSendsOnTheSameIdleRun(t *testing.T) {
	t.Parallel()
	e := newOrchEnv(t, "claude")
	e.client.setScreen("❯ \n")
	_, err := e.o.PromptExpectRun(bg(), "b", "any updates", "keep-warm:anchor-a", "r")
	if err != nil && lcKind(err) == ports.LcConflict {
		eq(t, conflictReason(t, err) != "superseded_run", true, err)
	}
	eq(t, scalarInt(t, e.store, "SELECT COUNT(*) FROM turns WHERE conversation_id='c' AND client_request_id='keep-warm:anchor-a'"), int64(1))
}

func TestPromptExpectRunRefusesARunThatIsNoLongerIdle(t *testing.T) {
	t.Parallel()
	e := newOrchEnv(t, "claude", "UPDATE runs SET agent_status='working' WHERE id='r';")
	_, err := e.o.PromptExpectRun(bg(), "b", "any updates", "keep-warm:anchor-a", "r")
	eq(t, conflictReason(t, err), "superseded_run")
	e.noDelivery(t)
}

func TestPromptExpectRunRefusesWhileATurnIsQueued(t *testing.T) {
	t.Parallel()
	e := newOrchEnv(t, "claude", "INSERT INTO turns (id, conversation_id, origin, status, delivery, created_at) VALUES ('q','c','web','queued','pending','2026-01-01T00:00:00.000Z');")
	_, err := e.o.PromptExpectRun(bg(), "b", "any updates", "keep-warm:anchor-a", "r")
	eq(t, conflictReason(t, err), "superseded_run")
	e.noDelivery(t)
}

func TestAnEmptyBoxWithoutEvidenceIsHandedToTheBackgroundWatch(t *testing.T) {
	t.Parallel()
	e := newOrchEnv(t, "claude")
	e.client.setScreen("❯ \n")
	e.f.result = delivery.Delivered{Kind: delivery.Unproven, Reason: "not_proven_submitted"}
	out, err := e.o.Prompt(bg(), "b", "Reply with PONG please", "late-proof-1")
	if err != nil {
		t.Fatal(err)
	}
	eq(t, out.Delivery, "unknown")
	eq(t, strings.Join(e.f.lateProof, ","), out.TurnID)
	eq(t, len(e.f.armed), 0, e.f.armed)
	eq(t, strings.Join(e.sf.delivered, ","), out.TurnID+"|unknown")
}

func TestIssue1483OwedUnknownWriteRearmsExpiredPending(t *testing.T) {
	t.Parallel()
	e := newOrchEnv(t, "claude")
	e.client.setScreen("❯ \n")
	e.f.result = delivery.Delivered{Kind: delivery.Unproven, Reason: "not_proven_submitted"}
	o := e.o
	o.d.Owed = failingDelivered{e.sf}
	_, err := o.Prompt(bg(), "b", "Reply with PONG please", "issue-1483-owed")
	var lc *ports.LcError
	if !errors.As(err, &lc) || lc.Kind != ports.LcUncommitted {
		t.Fatalf("want owed response, got %v", err)
	}
	eq(t, lc.Body["delivery"], any("unknown"))
	eq(t, len(e.f.lateProof), 0, "寫不進去的那一則交給欠帳補寫時再認領")
}

type failingDelivered struct{ *storeFakes }

func (f failingDelivered) Delivered(context.Context, ports.BotID, ports.TurnID, stop.DeliveryRecord) error {
	return errors.New("injected: cannot record unknown delivery")
}

func TestNrTargetRenameBeforeTurnAdmissionPreservesTheSameRun(t *testing.T) {
	t.Parallel()
	e := newOrchEnv(t, "claude", "UPDATE runs SET agent_name='prompt-test' WHERE id='r';")
	e.client.setScreen("❯ \n")
	e.o.beforeTurnCommit = func(string) { exec(t, e.store, "UPDATE runs SET agent_name='renamed' WHERE id='r'") }
	if _, err := e.o.Prompt(bg(), "b", "same pane after rename", "nr-target-rename"); err != nil {
		t.Fatal(err)
	}
	eq(t, scalarInt(t, e.store, "SELECT COUNT(*) FROM turns WHERE run_id='r'"), int64(1))
}

func TestNrTargetNativeSessionChangeBeforeAdmissionSendsNothing(t *testing.T) {
	t.Parallel()
	e := newOrchEnv(t, "claude")
	e.client.setScreen("❯ \n")
	e.o.beforeTurnCommit = func(string) {
		exec(t, e.store, "UPDATE runs SET native_session_id='replacement-session' WHERE id='r'")
	}
	_, err := e.o.Prompt(bg(), "b", "must not reach a replacement session", "nr-target-session-change")
	eq(t, conflictReason(t, err), "run_ended")
	eq(t, scalarInt(t, e.store, "SELECT COUNT(*) FROM turns WHERE run_id='r'"), int64(0))
	e.noDelivery(t)
}

func TestARunExitBeforeDirectTurnAdmissionSendsNothingAndAllowsACleanRetry(t *testing.T) {
	t.Parallel()
	e := newOrchEnv(t, "claude")
	e.client.setScreen("❯ \n")
	e.o.beforeTurnCommit = func(string) {
		exec(t, e.store, "UPDATE runs SET state='exited', ended_at='2026-01-01T00:00:05.000Z' WHERE id='r'")
	}
	_, err := e.o.Prompt(bg(), "b", "這句不能送進已結束的 run", "race-before-turn")
	eq(t, conflictReason(t, err), "run_ended")
	b := lcBody(t, err)
	eq(t, b["run_id"], any("r"))
	eq(t, b["retryable"], any(true))
	eq(t, b["sent"], any(false))
	eq(t, e.turns(t), int64(0))
	e.noDelivery(t)

	e.o.beforeTurnCommit = nil
	exec(t, e.store, "INSERT INTO runs (id, bot_id, state, agent_status, pane_id, herdr_session, native_session_id, started_at) VALUES ('r2','b','running','idle','pane','test','sess','2026-01-01T00:00:06.000Z')")
	out, err := e.o.Prompt(bg(), "b", "這句不能送進已結束的 run", "race-before-turn")
	if err != nil {
		t.Fatal(err)
	}
	eq(t, out.Delivery, "ok")
	eq(t, scalarInt(t, e.store, "SELECT COUNT(*) FROM turns WHERE conversation_id='c' AND client_request_id='race-before-turn'"), int64(1))
}

func TestARunExitAfterTurnAdmissionClosesTheNewTurn(t *testing.T) {
	t.Parallel()
	e := newOrchEnv(t, "claude")
	e.client.setScreen("❯ \n")
	var status string
	e.o.beforeTyping = func(string) {
		status = scalarString(t, e.store, "SELECT status FROM turns WHERE conversation_id='c' AND client_request_id='exit-after-admission'")
	}
	if _, err := e.o.Prompt(bg(), "b", "在退出之前建立的回合", "exit-after-admission"); err != nil {
		t.Fatal(err)
	}
	eq(t, status, "in_flight", "打字之前回合已 commit，run 結束的清理才看得到它")
}

func TestADirectSendIsMarkedAsTypingFromTheWindowCheckToTheRecord(t *testing.T) {
	t.Parallel()
	e := newOrchEnv(t, "claude")
	e.client.setScreen("❯ \n")
	typing := ""
	e.o.d.BeginTyping = func(bot ports.BotID, _ ports.TurnID) func() {
		typing = bot
		return func() {
			eq(t, len(e.sf.delivered), 1, "the mark ends only after the result is recorded")
			typing = ""
		}
	}
	e.o.beforeTyping = func(string) { eq(t, typing, "b") }
	if _, err := e.o.Prompt(bg(), "b", "hi", "typed"); err != nil {
		t.Fatal(err)
	}
	eq(t, typing, "")
}

func TestAnAgmDispatchQueuesBehindAnInFlightTurnButAUserPromptStillGets409(t *testing.T) {
	t.Parallel()
	e := newOrchEnv(t, "codex")
	e.busy(t)
	_, err := e.o.Prompt(bg(), "b", "使用者自己打的", "user-1")
	eq(t, lcKind(err), ports.LcConflict, err)

	agm := "agm-bot"
	out, err := e.o.PromptRelayedQueueable(bg(), "b", "AGM 派的工作", "agm-1", &agm, ports.QueueClassRelay)
	if err != nil {
		t.Fatal(err)
	}
	eq(t, out.Delivery, "queued")
	eq(t, scalarString(t, e.store, "SELECT status || '|' || IFNULL(run_id,'-') || '|' || prompt_text FROM turns WHERE id=?", out.TurnID), "queued|-|AGM 派的工作")

	again, err := e.o.PromptRelayedQueueable(bg(), "b", "AGM 派的工作", "agm-1", &agm, ports.QueueClassRelay)
	if err != nil {
		t.Fatal(err)
	}
	eq(t, again.TurnID+"|"+again.Delivery, out.TurnID+"|queued")
	_, err = e.o.PromptRelayedQueueable(bg(), "b", "另一件事", "agm-2", &agm, ports.QueueClassRelay)
	eq(t, lcKind(err), ports.LcConflict, err)
	eq(t, scalarInt(t, e.store, "SELECT COUNT(*) FROM turns WHERE conversation_id='c' AND status='queued'"), int64(1))
	e.noDelivery(t)
}

func TestAQueueAwaitingIdlePromptGoesToTheBusySendLane(t *testing.T) {
	t.Parallel()
	e := newOrchEnv(t, "agy")
	e.busy(t)
	out, err := e.o.PromptFromAPIQueueIfBusy(bg(), "b", "使用者的一句", "child-done:user-controlled", nil, TrustedRelay(nil), false, nil)
	if err != nil {
		t.Fatal(err)
	}
	eq(t, out.Delivery, "queued")
	eq(t, e.f.called("busy.queue|child-done:user-controlled"), 1)
	eq(t, strings.Join(e.f.flushes, ","), "queued", "agy 排進去就排一次 flush")
	eq(t, strings.Join(e.sf.images, ","), out.TurnID)
	e.noDelivery(t)
}

func TestAPaneTypedMarkerThatCannotBeWrittenIsARetryable409WithNoTurnLeft(t *testing.T) {
	t.Parallel()
	e := newOrchEnv(t, "claude")
	e.client.setScreen("❯ \n")
	e.f.result = delivery.Delivered{Kind: delivery.NotAttempted, Reason: "pane_typed_unwritable", Retry: true}
	_, err := e.o.Prompt(bg(), "b", "Reply with PONG please", "prompt-pane-typed")
	eq(t, conflictReason(t, err), "pane_typed_unwritable")
	eq(t, e.turns(t), int64(0))
}

func TestATurnTheRunEndAlreadyFailedIsLeftAloneAndAnsweredLikeAResendViaPrompt(t *testing.T) {
	t.Parallel()
	e := newOrchEnv(t, "claude")
	e.client.setScreen("❯ \n")
	e.f.result = delivery.Delivered{Kind: delivery.NotAttempted, Reason: "pane_typed_unwritable", Retry: true}
	e.f.onExecute = func() {
		exec(t, e.store, "INSERT INTO messages (id, conversation_id, turn_id, role, content, source, created_at) SELECT 'msg-run-ended', t.conversation_id, t.id, 'system', 'run ended: pane died', 'system', '2026-01-01T00:00:09.000Z' FROM turns t WHERE t.run_id='r' AND t.status='in_flight'")
		exec(t, e.store, "UPDATE turns SET status='failed', completed_at='2026-01-01T00:00:09.000Z' WHERE run_id='r' AND status='in_flight'")
	}
	out, err := e.o.Prompt(bg(), "b", "Reply with PONG please", "prompt-raced")
	if err != nil {
		t.Fatal(err)
	}
	eq(t, scalarString(t, e.store, "SELECT status FROM turns WHERE id=?", out.TurnID), "failed")
	eq(t, scalarString(t, e.store, "SELECT group_concat(role || ':' || content, '|') FROM (SELECT role, content FROM messages WHERE turn_id=? ORDER BY role)", out.TurnID),
		"system:run ended: pane died|user:Reply with PONG please")
	eq(t, out.MessageID != "", true)

	e.f.onExecute = nil
	again, err := e.o.Prompt(bg(), "b", "Reply with PONG please", "prompt-raced")
	if err != nil {
		t.Fatal(err)
	}
	eq(t, again.TurnID+"|"+again.MessageID+"|"+again.Delivery, out.TurnID+"|"+out.MessageID+"|"+out.Delivery)
	eq(t, e.f.called("execute"), 1, "重送拿冪等答案，不再打字")
}

func TestAnUnavailableRunSessionDoesNotCreateATurn(t *testing.T) {
	t.Parallel()
	e := newOrchEnv(t, "codex", "UPDATE runs SET pane_id=NULL, herdr_session='no-such-session' WHERE id='r';")
	e.runs.clientErr = lcUpstream("herdr session no-such-session unavailable")
	for _, crid := range []string{"prompt-1", "prompt-2"} {
		_, err := e.o.Prompt(bg(), "b", "first", crid)
		eq(t, lcKind(err), ports.LcUpstream, err)
		eq(t, e.turns(t), int64(0))
	}
	e.noDelivery(t)
}

func TestARelayedPromptRecordsWhoSentIt(t *testing.T) {
	t.Parallel()
	e := newOrchEnv(t, "codex")
	mine, err := e.o.PromptWith(bg(), "b", "使用者自己打的", "prompt-user", nil)
	if err != nil {
		t.Fatal(err)
	}
	eq(t, scalarString(t, e.store, "SELECT IFNULL(relay_from,'-') FROM messages WHERE id=?", mine.MessageID), "-")
	exec(t, e.store, "UPDATE turns SET status='completed' WHERE id=?", mine.TurnID)
	from := "daemon"
	relayed, err := e.o.PromptRelayed(bg(), "b", "排程派的", "prompt-daemon", nil, &from)
	if err != nil {
		t.Fatal(err)
	}
	eq(t, scalarString(t, e.store, "SELECT IFNULL(relay_from,'-') FROM messages WHERE id=?", relayed.MessageID), "daemon")
}

func heldWindow() window {
	return window{held: &ports.WindowHeld{Resource: "restart", Owner: "k8bw2f", Fence: 7, ExpiresAt: "2099-01-01T00:00:00Z"}}
}

func TestAHeldRestartWindowRefusesNewPromptsAndSaysWhoHoldsIt(t *testing.T) {
	t.Parallel()
	e := newOrchEnv(t, "codex")
	e.f.windows = []window{heldWindow()}
	_, err := e.o.Prompt(bg(), "b", "Reply with PONG please", "prompt-in-window")
	eq(t, conflictReason(t, err), "maintenance_window")
	b := lcBody(t, err)
	eq(t, b["held_by"], any("k8bw2f"))
	eq(t, b["resource"], any("restart"))
	eq(t, b["retryable"], any(true))
	eq(t, b["expires_at"] != "", true, b)
	eq(t, e.turns(t), int64(0))
	eq(t, len(e.sf.events), 0, e.sf.events)
	e.noDelivery(t)
}

func TestAReleasedWindowLetsTheSameRequestIDThroughAgain(t *testing.T) {
	t.Parallel()
	e := newOrchEnv(t, "codex")
	e.f.windows = []window{heldWindow()}
	_, err := e.o.Prompt(bg(), "b", "Reply with PONG please", "prompt-retry")
	eq(t, err != nil, true)
	e.f.windows = nil
	out, err := e.o.Prompt(bg(), "b", "Reply with PONG please", "prompt-retry")
	if err != nil {
		t.Fatal(err)
	}
	eq(t, out.Delivery != "failed", true, out)
	eq(t, e.turns(t), int64(1))
}

func TestTheControlPlaneHandshakeIsNotFenced(t *testing.T) {
	t.Parallel()
	e := newOrchEnv(t, "codex")
	e.f.windows = []window{heldWindow()}
	_, err := e.o.Prompt(bg(), "b", "使用者的", "prompt-user")
	eq(t, err != nil, true, "一般送入照擋")
	from := "daemon"
	if _, err := e.o.PromptControlPlane(bg(), "b", "AGM 啟動握手", "agm-bootstrap-v1", &from); err != nil {
		t.Fatal(err)
	}
}

func TestAWindowThatOpensWhileTheTurnCommitsTakesTheTurnBackOut(t *testing.T) {
	t.Parallel()
	e := newOrchEnv(t, "codex")
	e.f.windows = []window{{}, heldWindow()}
	_, err := e.o.Prompt(bg(), "b", "Reply with PONG please", "prompt-raced-window")
	eq(t, conflictReason(t, err), "maintenance_window")
	eq(t, lcBody(t, err)["held_by"], any("k8bw2f"))
	eq(t, e.turns(t), int64(0))
	e.noDelivery(t)
}

func TestARestartLeaseThatCannotBeReadRefusesThePromptInsteadOfLettingItThrough(t *testing.T) {
	t.Parallel()
	e := newOrchEnv(t, "codex")
	e.f.windows = []window{{unreadable: &ports.WindowUnreadable{Resource: "restart", Error: "no such table: supervisor_leases"}}}
	_, err := e.o.Prompt(bg(), "b", "Reply with PONG please", "prompt-unreadable")
	eq(t, err != nil, true)
	eq(t, e.turns(t), int64(0))
	e.noDelivery(t)

	e.f.windows = []window{heldWindow()}
	_, err = e.o.Prompt(bg(), "b", "Reply with PONG please", "prompt-unreadable")
	eq(t, conflictReason(t, err), "maintenance_window")

	e.f.windows = nil
	if _, err := e.o.Prompt(bg(), "b", "Reply with PONG please", "prompt-unreadable"); err != nil {
		t.Fatal(err)
	}
}

func TestALeaseThatBecomesUnreadableWhileTheTurnCommitsTakesTheTurnBackOut(t *testing.T) {
	t.Parallel()
	e := newOrchEnv(t, "codex")
	e.f.windows = []window{{}, {unreadable: &ports.WindowUnreadable{Resource: "restart", Error: "corrupt fence"}}}
	_, err := e.o.Prompt(bg(), "b", "Reply with PONG please", "prompt-lease-goes-bad")
	eq(t, err != nil, true)
	eq(t, e.turns(t), int64(0))
	e.noDelivery(t)
}

func TestAnAttachmentBindFailureClosesThePendingTurn(t *testing.T) {
	t.Parallel()
	e := newOrchEnv(t, "codex")
	e.f.bindErr = errors.New("bind failed")
	out, err := e.o.PromptWith(bg(), "b", "look", "prompt-attachments", []string{"att"})
	if err != nil {
		t.Fatal(err)
	}
	eq(t, out.Delivery, "failed")
	eq(t, len(e.sf.events) > 0 && e.sf.events[0].kind == "message_added", true, e.sf.events)
	eq(t, strings.Join(e.sf.closed, ","), out.TurnID+"|failed|delivery failed: attachment binding failed: bind failed")
	eq(t, len(e.f.ingested), 1)
	e.noDelivery(t)
}

func TestAnAttachmentBindFailureWhoseCloseCannotBeWrittenIsNotAPlainFailed(t *testing.T) {
	t.Parallel()
	e := newOrchEnv(t, "codex")
	e.f.bindErr = errors.New("bind failed")
	e.sf.closeErr = errors.New("disk I/O error")
	_, err := e.o.PromptWith(bg(), "b", "look", "prompt-attach-lost", []string{"att"})
	var lc *ports.LcError
	if !errors.As(err, &lc) || lc.Kind != ports.LcUncommitted {
		t.Fatalf("want owed response, got %v", err)
	}
	eq(t, lc.Body["delivery"], any("failed"))
	eq(t, scalarString(t, e.store, "SELECT status || '|' || delivery FROM turns WHERE id=?", lc.Body["turn_id"]), "in_flight|pending")
	e.noDelivery(t)
}

func TestTheUserPromptIsHandedToTheLedgerWithItsRelay(t *testing.T) {
	t.Parallel()
	e := newOrchEnv(t, "codex")
	out, err := e.o.PromptWith(bg(), "b", "請查 CI 失敗", "prompt-ledger", nil)
	if err != nil {
		t.Fatal(err)
	}
	eq(t, strings.Join(e.f.ingested, ","), out.MessageID+"||user")
	exec(t, e.store, "UPDATE turns SET status='completed' WHERE id=?", out.TurnID)
	if _, err := e.o.PromptExpectRun(bg(), "b", "any updates", "keep-warm-1", "r"); err != nil {
		t.Fatal(err)
	}
	eq(t, len(e.f.ingested), 2)
	eq(t, strings.HasSuffix(e.f.ingested[1], "||user"), true, e.f.ingested)
}

func TestAPromptToAnAPIBotGoesStraightToTheNativePath(t *testing.T) {
	t.Parallel()
	e := newOrchEnv(t, kinds.ClaudeAPI)
	e.f.apiOut = ports.PromptOut{TurnID: "t", MessageID: "m", Delivery: "ok"}
	out, err := e.o.Prompt(bg(), "b", "hi", "api-1")
	if err != nil {
		t.Fatal(err)
	}
	eq(t, out.TurnID, "t")
	eq(t, e.f.called("api|hi|api-1"), 1)
	eq(t, e.f.called("wake")+e.f.called("interrupt.settle"), 0, "api bot 不走 CLI 的鎖內收尾")
	eq(t, strings.Join(e.f.ingested, ","), "m||user")

	from := "x"
	_, err = e.o.PromptRelayed(bg(), "b", "hi", "api-2", nil, &from)
	var lc *ports.LcError
	eq(t, errors.As(err, &lc) && lc.Kind == ports.LcBad && lc.Message == "api_native_prompt_unsupported", true, err)
	_, err = e.o.Prompt(bg(), "b", "  ", "api-3")
	eq(t, errors.As(err, &lc) && lc.Message == "api_native_prompt_invalid", true, err)

	e.f.apiErr = &APIPromptError{Kind: APIPromptModelChanged, From: "a", To: "b"}
	_, err = e.o.Prompt(bg(), "b", "hi", "api-4")
	eq(t, conflictReason(t, err), "api_model_changed")
	eq(t, lcBody(t, err)["current_model"], any("b"))
	e.f.apiErr = errors.New("boom")
	_, err = e.o.Prompt(bg(), "b", "hi", "api-5")
	eq(t, lcKind(err), ports.LcUpstream)
}

func TestAShareTokenForAnotherBotIsNotFound(t *testing.T) {
	t.Parallel()
	e := newOrchEnv(t, "codex")
	other := "other"
	e.f.share = &other
	_, err := e.o.PromptFromShareWithToken(bg(), "b", "hi", "share-1", nil, TrustedRelay(nil), false, "tok")
	eq(t, lcKind(err), ports.LcNotFound, err)
	eq(t, e.f.called("share.touch"), 0)
	mine := "b"
	e.f.share = &mine
	if _, err := e.o.PromptFromShareWithToken(bg(), "b", "hi", "share-2", nil, TrustedRelay(nil), false, "tok"); err != nil {
		t.Fatal(err)
	}
	eq(t, e.f.called("share.touch"), 1)
}

func TestAPreviousUnknownTurnMustBeAbandonedFirst(t *testing.T) {
	t.Parallel()
	e := newOrchEnv(t, "codex", "INSERT INTO turns (id, conversation_id, origin, status, delivery, created_at) VALUES ('u','c','web','in_flight','unknown','2026-01-01T00:00:00.000Z');")
	_, err := e.o.Prompt(bg(), "b", "hi", "after-unknown")
	eq(t, lcKind(err), ports.LcConflict, err)
	eq(t, lcBody(t, err)["turn_id"], any("u"))
	e.noDelivery(t)
}

func TestAResumeGateQueuesARelayAndSchedulesARetry(t *testing.T) {
	t.Parallel()
	e := newOrchEnv(t, "codex")
	e.f.resumeWait = 3 * time.Second
	_, err := e.o.Prompt(bg(), "b", "hi", "resume-1")
	eq(t, conflictReason(t, err), "resume_unverified")
	eq(t, lcBody(t, err)["retry_after_s"], any(int64(3)))
	agm := "agm"
	out, err := e.o.PromptRelayedQueueable(bg(), "b", "hi", "resume-2", &agm, ports.QueueClassRelay)
	if err != nil {
		t.Fatal(err)
	}
	eq(t, out.Delivery, "queued")
	eq(t, strings.Join(e.f.flushes, ","), "retry:3s")
	e.noDelivery(t)
}

func TestInterruptGraceHoldsARelayButNotTheUsersOwnPrompt(t *testing.T) {
	t.Parallel()
	e := newOrchEnv(t, "codex")
	e.f.graceWait = 2 * time.Second
	agm := "agm"
	out, err := e.o.PromptRelayedQueueable(bg(), "b", "hi", "grace-1", &agm, ports.QueueClassRelay)
	if err != nil {
		t.Fatal(err)
	}
	eq(t, out.Delivery, "queued")
	eq(t, strings.Join(e.f.flushes, ","), "retry:2s")
	own, err := e.o.PromptFromAPIQueueIfBusy(bg(), "b", "mine", "grace-2", nil, TrustedRelay(nil), false, nil)
	if err != nil {
		t.Fatal(err)
	}
	eq(t, own.Delivery, "ok", "使用者自己的那一句不等打斷寬限")
}

func TestASendNowRefusedWhileBusyCarriesTheReason(t *testing.T) {
	t.Parallel()
	e := newOrchEnv(t, "codex")
	e.busy(t)
	e.f.codexOn = true
	_, err := e.o.PromptFromAPI(bg(), "b", "hi", "sn-1", nil, TrustedRelay(nil), true, nil)
	eq(t, lcKind(err), ports.LcConflict, err)
	eq(t, lcBody(t, err)["send_now_refused"], any(queue.CodexRestartNeeded.Code()))
	e.f.codexOn = false
	_, err = e.o.PromptFromAPI(bg(), "b", "hi", "sn-2", nil, TrustedRelay(nil), true, nil)
	eq(t, lcBody(t, err)["send_now_refused"], any(queue.UnsupportedKind.Code()))
	e.noDelivery(t)
}

func TestASendNowThatFellThroughIsClosedAndLabelled(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		kind              queue.SendNowKind
		delivery, sendNow string
	}{{queue.SendNowNotSent, "failed", "not_sent"}, {queue.SendNowUnknown, "unknown", "unknown"}} {
		e := newOrchEnv(t, "claude", `UPDATE runs SET status_json='{"version":"2.1.276 (Claude Code)","model_name":"Opus"}' WHERE id='r';`)
		e.client.setScreen("❯ \n")
		e.busy(t)
		e.f.sendNow = queue.SendNowOutcome{Kind: tc.kind, Reason: "typing_unanswered"}
		out, err := e.o.PromptFromAPI(bg(), "b", "hi", "sn-fell", nil, TrustedRelay(nil), true, nil)
		if err != nil {
			t.Fatal(err)
		}
		eq(t, out.Delivery+"|"+*out.SendNow, tc.delivery+"|"+tc.sendNow)
		eq(t, strings.Contains(e.sf.closed[0], "typing_unanswered"), true, e.sf.closed)
		eq(t, scalarInt(t, e.store, "SELECT COUNT(*) FROM turns WHERE id=? AND run_id IS NULL", out.TurnID), int64(1), "插隊的新回合不佔 run 的 in-flight 名額")
	}
}

func TestNewOrchestratorRefusesNilDeps(t *testing.T) {
	t.Parallel()
	_, err := NewOrchestrator(OrchestratorDeps{})
	eq(t, errors.Is(err, ErrMissingDeps), true, err)
}

func TestTheResumeNudgeIsQueuedOnTheDaemonNoticeLane(t *testing.T) {
	t.Parallel()
	e := newOrchEnv(t, "claude")
	var q interface {
		QueueNudge(ctx context.Context, conversationID, botID, text, clientRequestID, relayFrom string) (string, error)
	} = e.o
	_ = q
	turn, err := e.o.QueueNudge(bg(), "c", "b", NudgeText, NudgeCRIDPrefix+"r", "daemon")
	if err != nil {
		t.Fatal(err)
	}
	eq(t, scalarString(t, e.store, "SELECT status || '|' || queue_class || '|' || prompt_text FROM turns WHERE id=?", turn), "queued|"+string(ports.QueueClassDaemonNotice)+"|"+NudgeText)
	eq(t, scalarString(t, e.store, "SELECT relay_from FROM messages WHERE turn_id=?", turn), "daemon")
}

func TestPromptExpectRunLockedRunsUnderTheCallersGuard(t *testing.T) {
	t.Parallel()
	e := newOrchEnv(t, "claude", "UPDATE runs SET state='exited', ended_at='2026-01-01T00:00:01.000Z' WHERE id='r';"+
		"INSERT INTO runs (id, bot_id, state, agent_status, pane_id, herdr_session, started_at) VALUES ('rb','b','running','idle','pane','test','2026-01-01T00:00:02.000Z');")
	locks := appstate.NewBotLocks()
	guard, err := locks.LockBot(bg(), "b")
	if err != nil {
		t.Fatal(err)
	}
	defer guard.Unlock()
	_, err = e.o.PromptExpectRunLocked(bg(), guard, "b", "any updates", "keep-warm:anchor-a", "r")
	eq(t, conflictReason(t, err), "superseded_run")
	eq(t, e.turns(t), int64(0))
	e.noDelivery(t)
	_, err = e.o.PromptExpectRunLocked(bg(), nil, "b", "any updates", "keep-warm:anchor-b", "rb")
	eq(t, lcKind(err), ports.LcNotFound)
	other, err := locks.LockBot(bg(), "other")
	if err != nil {
		t.Fatal(err)
	}
	defer other.Unlock()
	released, err := appstate.NewBotLocks().LockBot(bg(), "b")
	if err != nil {
		t.Fatal(err)
	}
	released.Unlock()
	for _, g := range []ports.BotLockGuard{other, released} {
		_, err = e.o.PromptExpectRunLocked(bg(), g, "b", "any updates", "keep-warm:anchor-c", "rb")
		eq(t, lcKind(err), ports.LcUpstream)
	}
	eq(t, e.turns(t), int64(0))
	e.noDelivery(t)
}

func TestDispatchDeadlineAfterTypingDoesNotRetypeOnRetry(t *testing.T) {
	t.Parallel()
	e := newOrchEnv(t, "codex")
	from := "patrol"
	e.f.executeFn = func(ctx context.Context, c Client, deliver string) (delivery.Delivered, error) {
		if err := c.PaneSendText(context.Background(), "pane", deliver); err != nil {
			return delivery.Delivered{}, err
		}
		<-ctx.Done()
		return delivery.Delivered{}, ctx.Err()
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	out, err := e.o.PromptRelayedQueueable(ctx, "b", "assignment text", "crid-deadline-1", &from, ports.QueueClassRelay)
	cancel()
	if err == nil && out.Delivery == "ok" {
		t.Fatalf("first attempt reported delivered-ok after the deadline: %+v", out)
	}
	eq(t, len(e.client.texts), 1, e.client.texts)
	turnID := scalarString(t, e.store, "SELECT id FROM turns WHERE client_request_id='crid-deadline-1'")

	e.f.executeFn = func(context.Context, Client, string) (delivery.Delivered, error) {
		return delivery.Delivered{Kind: delivery.Submitted}, nil
	}
	out2, err2 := e.o.PromptRelayedQueueable(context.Background(), "b", "assignment text", "crid-deadline-1", &from, ports.QueueClassRelay)
	if err2 != nil {
		t.Fatalf("retry: %v", err2)
	}
	eq(t, out2.TurnID, turnID, out2)
	eq(t, len(e.client.texts), 1, e.client.texts)
}

func TestAPromptForABotInPhoneModeWaitsOrIsRefused(t *testing.T) {
	e := newOrchEnv(t, "claude")
	e.o.d.OnPhone = func(string) bool { return true }
	out, err := e.o.PromptFromAPIQueueIfBusy(bg(), "b", "later", "phone-1", nil, TrustedRelay(nil), false, nil)
	if err != nil || out.Delivery != "queued" {
		t.Fatalf("%+v %v", out, err)
	}
	run := "r"
	_, err = e.o.inner(bg(), PromptRequest{BotID: "b", Text: "now", ClientRequestID: "phone-2", Relay: TrustedRelay(nil), ExpectedRun: &run}, nil)
	eq(t, conflictReason(t, err), "phone_mode")
	bot, err := readBot(bg(), e.store, "b")
	if err != nil || bot == nil {
		t.Fatal(err)
	}
	_, err = e.o.sendQueuedTurnNowLocked(bg(), nil, *bot, out.TurnID, run)
	eq(t, conflictReason(t, err), "phone_mode")
}

func TestAPlainSendGoesBehindTheMessagesThatAreWaiting(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		send   func(o *Orchestrator) (ports.PromptOut, error)
		queues bool
	}{
		"a plain send": {func(o *Orchestrator) (ports.PromptOut, error) {
			return o.PromptFromAPI(bg(), "b", "later", "m3", nil, TrustedRelay(nil), false, nil)
		}, true},
		"send now": {func(o *Orchestrator) (ports.PromptOut, error) {
			return o.PromptFromAPI(bg(), "b", "later", "m3", nil, TrustedRelay(nil), true, nil)
		}, false},
		"a daemon notice": {func(o *Orchestrator) (ports.PromptOut, error) {
			return o.PromptFromAPI(bg(), "b", "later", "m3", nil, DaemonNoticeRelay(nil), false, nil)
		}, false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e := newOrchEnv(t, "claude")
			e.client.setScreen("❯ \n")
			if err := e.store.Write(bg(), func(q db.CoreConn) error {
				_, err := q.ExecContext(bg(), "INSERT INTO turns (id, conversation_id, origin, status, delivery, prompt_text, awaits_start, created_at) VALUES ('m2','c','web','queued','pending','earlier',1,'2026-01-01T00:00:00.000Z')")
				return err
			}); err != nil {
				t.Fatal(err)
			}
			out, err := c.send(e.o)
			if err != nil {
				t.Fatal(err)
			}
			eq(t, out.Delivery == "queued", c.queues, out.Delivery)
			eq(t, e.f.called("execute|") == 0, c.queues)
			if c.queues {
				eq(t, strings.Join(e.f.flushes, ","), "queued")
			}
		})
	}
}
