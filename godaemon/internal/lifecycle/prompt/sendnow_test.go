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
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/messages"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/queue"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/stop"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/localfs"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports/portstest"
)

type snScript struct {
	refused     *queue.Delivered
	typing      queue.Typing
	typingErr   error
	keys        []error
	landed      []queue.Landed
	retry       bool
	confirm     queue.Delivered
	confirmErr  error
	onConfirm   func()
	proofShown  bool
	presses     int
	typed       int
	lastTyped   string
	prepareSeen []bool
}

func (s *snScript) PrepareDelivery(_ context.Context, _ queue.RunClient, _ db.Run, _ db.Bot, _ string, _ queue.Plan, submitSendNow bool) (queue.Ready, *queue.Delivered) {
	s.prepareSeen = append(s.prepareSeen, submitSendNow)
	return "ready", s.refused
}
func (s *snScript) TypeDeliveryText(_ context.Context, _ queue.RunClient, _ db.Run, _ db.Bot, text string, _ queue.Ready) (queue.Typing, error) {
	s.typed++
	s.lastTyped = text
	return s.typing, s.typingErr
}
func (s *snScript) PressSubmit(context.Context, queue.RunClient, queue.Typed) error {
	s.presses++
	if s.presses > len(s.keys) {
		return nil
	}
	return s.keys[s.presses-1]
}
func (s *snScript) RetrySubmitReady(context.Context, queue.RunClient, string, string, queue.Typed) (bool, error) {
	return s.retry, nil
}
func (s *snScript) SendNowLanded(context.Context, queue.RunClient, db.Run, db.Bot, string, queue.Typed) queue.Landed {
	if s.presses > len(s.landed) {
		return queue.Landed{Kind: queue.LandedUnknown}
	}
	return s.landed[s.presses-1]
}
func (s *snScript) ConfirmSendNow(context.Context, queue.RunClient, db.Run, db.Bot, string, queue.Typed) (queue.Delivered, error) {
	if s.onConfirm != nil {
		s.onConfirm()
	}
	return s.confirm, s.confirmErr
}

type snProof struct{ s *snScript }

func (p snProof) Shows(context.Context) bool { return p.s.proofShown }

func (s *snScript) SentProofOf(queue.Typed, string) queue.SentProof { return snProof{s} }

type stopWorld struct {
	mu         sync.Mutex
	deliveries []string
}

func (w *stopWorld) EmitTurn(context.Context, ports.TurnID)                    {}
func (w *stopWorld) EmitMessageAdded(context.Context, ports.BotID, db.Message) {}
func (w *stopWorld) BotStatusChanged(context.Context, ports.BotID) error       { return nil }
func (w *stopWorld) WithdrawWaitingTx(context.Context, db.CoreConn, ports.BotID) ([]stop.Withdrawn, error) {
	return nil, nil
}
func (w *stopWorld) AnnounceRevoked(context.Context, ports.TurnID, stop.Revoked) {}
func (w *stopWorld) RevokeOrphanedQueuedTurns(context.Context, ports.BotID, string) []ports.TurnID {
	return nil
}
func (w *stopWorld) RefuseHandedOff(context.Context, ports.BotID) error              { return nil }
func (w *stopWorld) RefreshBackgroundJobs(context.Context, db.Run, string) bool      { return true }
func (w *stopWorld) BackgroundJobsCount(ports.RunID) (uint32, bool)                  { return 0, true }
func (w *stopWorld) StopPreview(context.Context, ports.BotID, *ports.HostFence) bool { return true }
func (w *stopWorld) RestartInProgress(ports.BotID) bool                              { return false }
func (w *stopWorld) CancelAPIErrorNudge(ports.BotID)                                 {}
func (w *stopWorld) ReconcileHost(context.Context, ports.HostID) error               { return nil }
func (w *stopWorld) TurnEchoTexts(context.Context, ports.TurnID) ([]string, error)   { return nil, nil }
func (w *stopWorld) CodexPartialReply(string, []string) (string, bool)               { return "", false }
func (w *stopWorld) RecordDelivery(_ context.Context, _ ports.BotID, turn ports.TurnID, rec stop.DeliveryRecord, _ string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.deliveries = append(w.deliveries, string(turn)+"|"+rec.Stored)
}
func (w *stopWorld) RestoreAgyEcho(context.Context, ports.HostFence, ports.SessionID, string) {}
func (w *stopWorld) ClearAgyBusy(context.Context, ports.RunID) error                          { return nil }
func (w *stopWorld) ClearAgyBusyForFailedTurn(context.Context, ports.TurnID) error            { return nil }
func (w *stopWorld) ObserveIdle(ports.RunID, string)                                          {}
func (w *stopWorld) IdleFor(ports.RunID) (time.Duration, bool)                                { return 0, true }
func (w *stopWorld) LocalTranscriptAllowed(context.Context, db.Bot, string) bool              { return true }
func (w *stopWorld) CodexInterruptedAfter(context.Context, db.Bot, db.Run, []string) bool {
	return false
}

type stopAPI struct{}

func (stopAPI) RecoveryReady() bool { return true }
func (stopAPI) BeginStop(context.Context, stop.APIRunKey, stop.APIBeginStopMode) (stop.APIBeginStopResult, error) {
	return stop.APIBeginStopResult{}, errors.New("not an api bot")
}
func (stopAPI) StopProof(_ context.Context, k stop.APIRunKey) (stop.APIRunKey, error) { return k, nil }
func (stopAPI) CancelAndJoin(context.Context, stop.APITurnKey) error                  { return nil }
func (stopAPI) InterruptTurn(context.Context, stop.APITurnKey) (bool, error)          { return false, nil }
func (stopAPI) RecoverUnknown(context.Context, ports.RunID) error                     { return nil }

type stopHosts struct{ *portstest.FakeHostRuntime }

func (h stopHosts) RunIfCurrent(ctx context.Context, fence ports.HostFence, fn func(context.Context) error) (bool, error) {
	return true, fn(ctx)
}

type snEnv struct {
	*orchEnv
	sn    *snScript
	stop  *stop.Service
	world *stopWorld
}

const sendNowKeyStatus = `UPDATE runs SET status_json='{"version":"2.1.275 (Claude Code)","model_name":"Opus"}', agent_status='working' WHERE id='r';`

func newSendNowEnvStop(t *testing.T, e *orchEnv) *stop.Service {
	t.Helper()
	svc, _ := newStopFor(t, e)
	return svc
}

func newStopFor(t *testing.T, e *orchEnv) (*stop.Service, *stopWorld) {
	t.Helper()
	log := &portstest.CallLog{}
	tasks := appstate.NewBackground()
	t.Cleanup(func() {
		tasks.Stop()
		tasks.Wait()
	})
	w := &stopWorld{}
	svc, err := stop.New(stop.Deps{Store: e.store, Locks: appstate.NewBotLocks(), Herdr: portstest.NewFakeHerdrPort(log),
		Hosts: stopHosts{portstest.NewFakeHostRuntime(log)}, Clock: portstest.NewFakeClock(time.Date(2026, 9, 16, 12, 0, 0, 0, time.UTC).UnixMilli()),
		Tasks: tasks, FS: localfs.New(), Transcripts: portstest.NewFakeTranscriptAccess(), Events: w, Status: w,
		Watches: messages.NewPaneWatches(), Queue: w, Runtime: w, Turns: w, API: stopAPI{}})
	if err != nil {
		t.Fatal(err)
	}
	return svc, w
}

func newSendNowEnv(t *testing.T, seed ...string) *snEnv {
	t.Helper()
	e := newOrchEnv(t, "claude", append([]string{sendNowKeyStatus}, seed...)...)
	e.client.setScreen("❯ \n")
	svc, w := newStopFor(t, e)
	sn := &snScript{typing: queue.Typing{Typed: "typed"}, confirm: queue.Delivered{Kind: queue.Submitted}}
	e.o.d.SendNow = queue.SendNow{Services: sn, Interruption: svc}
	e.o.d.Interrupt = svc
	return &snEnv{orchEnv: e, sn: sn, stop: svc, world: w}
}

func (e *snEnv) sendNow(t *testing.T, text, crid string) (ports.PromptOut, error) {
	t.Helper()
	return e.o.PromptFromAPI(bg(), "b", text, crid, nil, TrustedRelay(nil), true, nil)
}

func (e *snEnv) status(t *testing.T, turn string) string {
	return scalarString(t, e.store, "SELECT status FROM turns WHERE id=?", turn)
}

func (e *snEnv) notes(t *testing.T, turn string) string {
	return scalarString(t, e.store, "SELECT IFNULL(group_concat(content, '|'), '') FROM messages WHERE turn_id=? AND role='system'", turn)
}

func (e *snEnv) inFlight(t *testing.T) int64 {
	return scalarInt(t, e.store, "SELECT COUNT(*) FROM turns WHERE conversation_id='c' AND status='in_flight'")
}

func (e *snEnv) runningUntouched(t *testing.T) {
	t.Helper()
	eq(t, e.status(t, "busy"), "in_flight", "沒打斷就不收舊回合")
	eq(t, e.notes(t, "busy"), "", "不留被插隊打斷的說明")
}

func (e *snEnv) closedAs(t *testing.T, turn, delivery, contains string) {
	t.Helper()
	for _, c := range e.sf.closed {
		if strings.HasPrefix(c, turn+"|"+delivery+"|") && strings.Contains(c, contains) {
			return
		}
	}
	t.Fatalf("turn %s not closed as %s with %q: %v", turn, delivery, contains, e.sf.closed)
}

func TestASendNowClosesTheTurnItInterruptedAndDeliversTheNewOne(t *testing.T) {
	t.Parallel()
	e := newSendNowEnv(t)
	e.busy(t)
	out, err := e.sendNow(t, "先看這句", "sn-1")
	if err != nil {
		t.Fatal(err)
	}
	eq(t, *out.SendNow+"|"+out.Delivery, "interrupted|ok")
	eq(t, e.status(t, "busy"), "failed")
	eq(t, e.notes(t, "busy"), stop.SendNowNote)
	eq(t, e.status(t, out.TurnID), "in_flight")
	eq(t, scalarString(t, e.store, "SELECT IFNULL(run_id,'-') FROM turns WHERE id=?", out.TurnID), "r", "新的那一則掛回 run")
	eq(t, e.inFlight(t), int64(1))
	eq(t, e.sn.presses, 1)
	eq(t, e.sn.prepareSeen[0], false, "插隊送出不是 steer")
	eq(t, scalarString(t, e.store, "SELECT sent_via FROM messages WHERE id=?", out.MessageID), "send_now")
}

func TestASendNowRefusedBeforeAnyKeyLeavesTheRunningTurnAlone(t *testing.T) {
	t.Parallel()
	e := newSendNowEnv(t)
	e.busy(t)
	e.sn.refused = &queue.Delivered{Kind: queue.NotAttempted, Reason: "pane_typed_unwritable", Retry: true}
	_, err := e.sendNow(t, "先看這句", "sn-x")
	eq(t, lcBody(t, err)["sent"], any(false))
	eq(t, e.sn.presses+e.sn.typed, 0)
	e.runningUntouched(t)
	eq(t, e.inFlight(t), int64(1))
	eq(t, e.turns(t), int64(1), "新的那一則沒有留下任何列")
}

func TestASendNowWhoseTextHerdrRefusedLeavesTheRunningTurnAlone(t *testing.T) {
	t.Parallel()
	e := newSendNowEnv(t)
	e.busy(t)
	e.sn.typingErr = &herdr.HerdrError{Code: "refused", Message: "no"}
	_, err := e.sendNow(t, "先看這句", "sn-refused")
	b := lcBody(t, err)
	eq(t, b["sent"], any(false))
	eq(t, b["retryable"], any(true))
	eq(t, e.sn.presses, 0)
	e.runningUntouched(t)
	eq(t, e.turns(t), int64(1))
}

func TestASendNowWhoseLaterPasteChunkWasRefusedIsNotToldThatNothingLanded(t *testing.T) {
	t.Parallel()
	e := newSendNowEnv(t)
	e.busy(t)
	e.sn.typing = queue.Typing{Done: queue.Delivered{Kind: queue.Unproven, Reason: "partial_paste"}}
	out, err := e.sendNow(t, strings.Repeat("x", 1500), "sn-partial")
	if err != nil {
		t.Fatal(err)
	}
	eq(t, *out.SendNow+"|"+out.Delivery, "not_sent|failed")
	eq(t, e.sn.presses, 0, "半段留在框裡就不按送出鍵")
	e.runningUntouched(t)
	e.closedAs(t, out.TurnID, "failed", "輸入框")
}

func TestASendNowWhoseTypingWentUnansweredDoesNotPressTheKeyOrCloseTheRunningTurn(t *testing.T) {
	t.Parallel()
	e := newSendNowEnv(t)
	e.busy(t)
	e.sn.typingErr = errors.New("connection dropped after send")
	out, err := e.sendNow(t, "先看這句", "sn-typing-unknown")
	if err != nil {
		t.Fatal(err)
	}
	eq(t, *out.SendNow+"|"+out.Delivery, "not_sent|failed")
	eq(t, e.sn.presses, 0)
	e.runningUntouched(t)
	e.closedAs(t, out.TurnID, "failed", "輸入框")
	eq(t, scalarString(t, e.store, "SELECT IFNULL(run_id,'-') FROM turns WHERE id=?", out.TurnID), "-", "不佔 run 的 in-flight 名額")
}

func TestSomeoneTypingAfterTheSendNowWasPreparedNeverGetsMergedIntoIt(t *testing.T) {
	t.Parallel()
	e := newSendNowEnv(t)
	e.busy(t)
	e.sn.typing = queue.Typing{Done: queue.Delivered{Kind: queue.NotAttempted, Reason: "composer_busy", Retry: true}}
	_, err := e.sendNow(t, "先看這句", "sn-draft")
	eq(t, conflictReason(t, err), "composer_busy")
	eq(t, lcBody(t, err)["sent"], any(false))
	eq(t, e.sn.presses, 0)
	e.runningUntouched(t)
	eq(t, e.turns(t), int64(1))
}

func TestASendNowKeyThatHerdrRefusedDoesNotCountAsAnInterruption(t *testing.T) {
	t.Parallel()
	e := newSendNowEnv(t)
	e.busy(t)
	e.sn.keys = []error{&herdr.HerdrError{Code: "refused"}}
	out, err := e.sendNow(t, "先看這句", "sn-key-refused")
	if err != nil {
		t.Fatal(err)
	}
	eq(t, *out.SendNow+"|"+out.Delivery, "not_sent|failed")
	e.runningUntouched(t)
	e.closedAs(t, out.TurnID, "failed", "")
}

func TestASendNowThatFellThroughAndCouldNotBeClosedIsOwed(t *testing.T) {
	t.Parallel()
	e := newSendNowEnv(t)
	e.busy(t)
	e.sn.keys = []error{&herdr.HerdrError{Code: "refused"}}
	e.sf.closeErr = errors.New("disk I/O error")
	_, err := e.sendNow(t, "先看這句", "sn-fell-lost")
	var lc *ports.LcError
	if !errors.As(err, &lc) || lc.Kind != ports.LcUncommitted {
		t.Fatalf("want owed, got %v", err)
	}
	eq(t, lc.Body["delivery"], any("failed"))
	eq(t, e.status(t, lc.Body["turn_id"].(string)), "in_flight", "寫不進去就是還沒收")
	e.runningUntouched(t)
}

func TestAFailureAfterTheSendNowKeyWasAcceptedStillClosesTheInterruptedTurn(t *testing.T) {
	t.Parallel()
	e := newSendNowEnv(t)
	e.busy(t)
	e.sn.confirm = queue.Delivered{Kind: queue.Unproven, Reason: "not_proven_submitted"}
	out, err := e.sendNow(t, "先看這句", "sn-after-key")
	if err != nil {
		t.Fatal(err)
	}
	eq(t, *out.SendNow+"|"+out.Delivery, "interrupted|unknown")
	eq(t, e.status(t, "busy"), "failed")
	eq(t, e.notes(t, "busy"), stop.SendNowNote)
	eq(t, e.status(t, out.TurnID), "in_flight")
	eq(t, e.inFlight(t), int64(1))
	eq(t, strings.Join(e.f.lateProof, ","), out.TurnID, "結果不明交給背景補證")
}

func TestAnUnansweredSendNowKeyThatDidLandIsProvenByTheTranscript(t *testing.T) {
	t.Parallel()
	e := newSendNowEnv(t)
	e.busy(t)
	e.sn.keys = []error{errors.New("rpc dropped")}
	e.sn.landed = []queue.Landed{{Kind: queue.LandedYes, Delivered: queue.Delivered{Kind: queue.Submitted}}}
	out, err := e.sendNow(t, "先看這句", "sn-key-landed")
	if err != nil {
		t.Fatal(err)
	}
	eq(t, *out.SendNow+"|"+out.Delivery, "interrupted|ok")
	eq(t, e.status(t, "busy"), "failed")
	eq(t, e.notes(t, "busy"), stop.SendNowNote)
	eq(t, e.sn.presses, 1, "證據已經說送出了，不再按")
}

func TestAnUnansweredSendNowKeyThatDidNotLandIsPressedOnceMore(t *testing.T) {
	t.Parallel()
	e := newSendNowEnv(t)
	e.busy(t)
	e.sn.keys = []error{errors.New("rpc dropped"), nil}
	e.sn.landed = []queue.Landed{{Kind: queue.LandedNo}}
	e.sn.retry = true
	out, err := e.sendNow(t, "先看這句", "sn-key-again")
	if err != nil {
		t.Fatal(err)
	}
	eq(t, *out.SendNow+"|"+out.Delivery, "interrupted|ok")
	eq(t, e.sn.presses, 2)
	eq(t, e.status(t, "busy"), "failed")
	eq(t, e.notes(t, "busy"), stop.SendNowNote)
}

func TestAnUnansweredSendNowKeyThatNeverLandedLeavesTheRunningTurnAlone(t *testing.T) {
	t.Parallel()
	e := newSendNowEnv(t)
	e.busy(t)
	e.sn.keys = []error{errors.New("rpc dropped"), errors.New("rpc dropped")}
	e.sn.landed = []queue.Landed{{Kind: queue.LandedNo}, {Kind: queue.LandedNo}}
	e.sn.retry = true
	out, err := e.sendNow(t, "先看這句", "sn-key-lost")
	if err != nil {
		t.Fatal(err)
	}
	eq(t, *out.SendNow, "not_sent")
	e.runningUntouched(t)
	e.closedAs(t, out.TurnID, "failed", "插隊送出沒有送出")
}

func TestAnUnknownSendNowIsSettledByTheEvidenceThatArrivesLater(t *testing.T) {
	t.Parallel()
	e := newSendNowEnv(t)
	e.busy(t)
	e.sn.keys = []error{errors.New("rpc dropped")}
	e.sn.landed = []queue.Landed{{Kind: queue.LandedUnknown}}
	out, err := e.sendNow(t, "先看這句", "sn-unknown")
	if err != nil {
		t.Fatal(err)
	}
	eq(t, *out.SendNow, "unknown")
	e.runningUntouched(t)
	e.closedAs(t, out.TurnID, "unknown", "結果不明")
	eq(t, e.stop.SettleLocked(bg(), "b", stop.EvidenceNothing), error(nil))
	e.runningUntouched(t)
	e.sn.proofShown = true
	eq(t, e.stop.SettleLocked(bg(), "b", stop.EvidenceEcho), error(nil))
	eq(t, e.status(t, "busy"), "failed", "證據到了：舊回合確實被插隊打斷")
	eq(t, e.notes(t, "busy"), stop.SendNowNote)
}

func TestASendNowWhoseBookkeepingCouldNotBeWrittenIsSettledLaterWithoutPressingAgain(t *testing.T) {
	t.Parallel()
	e := newSendNowEnv(t, "CREATE TABLE lose_close (on_ INTEGER); INSERT INTO lose_close VALUES (1);"+
		"CREATE TRIGGER lost_close BEFORE UPDATE OF status ON turns WHEN OLD.id = 'busy' AND (SELECT COUNT(*) FROM lose_close) > 0 BEGIN SELECT RAISE(ABORT, 'disk I/O error'); END;")
	e.busy(t)
	_, err := e.sendNow(t, "先看這句", "sn-owed")
	var lc *ports.LcError
	if !errors.As(err, &lc) || lc.Kind != ports.LcUncommitted {
		t.Fatalf("want 503, got %v", err)
	}
	eq(t, lc.Body["error"], any(sendNowUncommitted))
	eq(t, lc.Body["sent"], any(true))
	eq(t, lc.Body["interrupted_turn_id"], any("busy"))
	eq(t, e.sn.presses, 1)
	exec(t, e.store, "DELETE FROM lose_close")
	again, err := e.sendNow(t, "先看這句", "sn-owed")
	if err != nil {
		t.Fatal(err)
	}
	eq(t, e.status(t, "busy"), "failed")
	eq(t, e.notes(t, "busy"), stop.SendNowNote)
	eq(t, e.status(t, again.TurnID), "in_flight")
	eq(t, e.inFlight(t), int64(1))
	eq(t, e.sn.presses, 1, "補收尾不按鍵")
	eq(t, scalarString(t, e.store, "SELECT IFNULL(run_id,'-') FROM turns WHERE id=?", again.TurnID), "r")
}

func TestASendNowWhoseBookkeepingFailedOnlyForAMomentIsSettledOnTheSpot(t *testing.T) {
	t.Parallel()
	e := newSendNowEnv(t, "CREATE TABLE lose_close (on_ INTEGER); INSERT INTO lose_close VALUES (1);"+
		"CREATE TRIGGER lost_close BEFORE UPDATE OF status ON turns WHEN OLD.id = 'busy' AND (SELECT COUNT(*) FROM lose_close) > 0 BEGIN SELECT RAISE(ABORT, 'database is locked'); END;")
	e.busy(t)
	e.sn.onConfirm = func() { exec(t, e.store, "DELETE FROM lose_close") }
	out, err := e.sendNow(t, "先看這句", "sn-owed-briefly")
	if err != nil {
		t.Fatal(err)
	}
	eq(t, *out.SendNow+"|"+out.Delivery, "interrupted|ok")
	eq(t, e.status(t, "busy"), "failed")
	eq(t, e.status(t, out.TurnID), "in_flight")
	eq(t, scalarString(t, e.store, "SELECT IFNULL(run_id,'-') FROM turns WHERE id=?", out.TurnID), "r")
	eq(t, e.sn.presses, 1)
}

func TestTwoSendNowsInARowNeverLeaveTwoInFlightTurns(t *testing.T) {
	t.Parallel()
	e := newSendNowEnv(t)
	e.busy(t)
	first, err := e.sendNow(t, "第一句", "sn-1")
	if err != nil {
		t.Fatal(err)
	}
	second, err := e.sendNow(t, "第二句", "sn-2")
	if err != nil {
		t.Fatal(err)
	}
	eq(t, *second.SendNow, "interrupted")
	eq(t, e.status(t, first.TurnID), "failed")
	eq(t, e.status(t, second.TurnID), "in_flight")
	eq(t, e.inFlight(t), int64(1))
}

func TestAnOldClaudeOrAnotherKindKeepsTheExistingBehaviour(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ kind, status, code string }{
		{"claude", `{"version":"2.1.274 (Claude Code)"}`, "send_now_cli_too_old"},
		{"claude", "", "send_now_version_unknown"},
		{"codex", `{"version":"2.1.275 (Claude Code)"}`, "send_now_unsupported_kind"},
		{"grok", `{"version":"2.1.275 (Claude Code)"}`, "send_now_unsupported_kind"},
	} {
		seed := "UPDATE runs SET status_json=NULL WHERE id='r';"
		if tc.status != "" {
			seed = "UPDATE runs SET status_json='" + tc.status + "' WHERE id='r';"
		}
		e := newSendNowEnv(t, seed, "UPDATE bots SET kind='"+tc.kind+"' WHERE id='b';")
		e.busy(t)
		_, err := e.sendNow(t, "插不進去", "sn-1")
		eq(t, conflictReason(t, err), "a turn is already in flight", tc.kind)
		b := lcBody(t, err)
		eq(t, b["send_now_refused"], any(tc.code), tc.kind)
		eq(t, b["send_now_message"] != "", true)
		e.runningUntouched(t)
		eq(t, e.inFlight(t), int64(1))
		eq(t, e.sn.presses+e.sn.typed, 0)
	}
}

func TestASendNowWithNothingInFlightIsAnOrdinarySend(t *testing.T) {
	t.Parallel()
	e := newSendNowEnv(t, "UPDATE runs SET agent_status='idle' WHERE id='r';")
	out, err := e.sendNow(t, "現在有空嗎", "sn-1")
	if err != nil {
		t.Fatal(err)
	}
	eq(t, *out.SendNow, "idle")
	eq(t, e.inFlight(t), int64(1))
	eq(t, e.sn.presses+e.sn.typed, 0, "沒有回合可以打斷就不走插隊")
	eq(t, e.f.called("execute"), 1)
	eq(t, scalarString(t, e.store, "SELECT IFNULL(sent_via,'-') FROM messages WHERE id=?", out.MessageID), "-")
}

func TestASendNowOwedWhileItsConfirmationFailedRecordsAnUnknownDelivery(t *testing.T) {
	t.Parallel()
	e := newSendNowEnv(t, "CREATE TABLE lose_close (on_ INTEGER); INSERT INTO lose_close VALUES (1);"+
		"CREATE TRIGGER lost_close BEFORE UPDATE OF status ON turns WHEN OLD.id = 'busy' AND (SELECT COUNT(*) FROM lose_close) > 0 BEGIN SELECT RAISE(ABORT, 'disk I/O error'); END;")
	e.busy(t)
	e.sn.confirmErr = errors.New("pane.read refused")
	_, err := e.sendNow(t, "先看這句", "sn-unconfirmed")
	var lc *ports.LcError
	if !errors.As(err, &lc) || lc.Kind != ports.LcUncommitted {
		t.Fatalf("want 503, got %v", err)
	}
	newTurn := lc.Body["turn_id"].(string)
	eq(t, lc.Body["error"], any(sendNowUncommitted))
	eq(t, e.sn.presses, 1)
	exec(t, e.store, "DELETE FROM lose_close")
	if _, err := e.sendNow(t, "先看這句", "sn-unconfirmed"); err != nil {
		t.Fatal(err)
	}
	eq(t, e.status(t, "busy"), "failed")
	eq(t, e.status(t, newTurn), "in_flight")
	eq(t, strings.Join(e.world.deliveries, ","), newTurn+"|unknown", "鍵按過、證不出來：記成 unknown")
	eq(t, e.sn.presses, 1, "補的時候不再按鍵")
	eq(t, e.sn.typed, 1, "也不再打字")
}
