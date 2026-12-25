package prompt

import (
	"context"
	"database/sql"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/attachsweep"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/stop"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

type event struct {
	kind    string
	payload map[string]any
}

type storeFakes struct {
	replacedIn *db.CoreStore
	mu         sync.Mutex
	events     []event
	changed    []string
	closed     []string
	closeErr   error
	tasks      []func(context.Context)
	images     []string
	delivered  []string
}

func (f *storeFakes) Emit(_ context.Context, kind string, payload any) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	p, _ := payload.(map[string]any)
	f.events = append(f.events, event{kind, p})
	return nil
}
func (f *storeFakes) TurnChanged(_ context.Context, turn ports.TurnID) error {
	f.changed = append(f.changed, string(turn))
	return nil
}
func (f *storeFakes) Closed(_ context.Context, _ ports.BotID, turn ports.TurnID, delivery, note string) (bool, error) {
	f.closed = append(f.closed, string(turn)+"|"+delivery+"|"+note)
	if f.replacedIn != nil && f.closeErr == nil {
		if err := f.replacedIn.Write(testCtx, func(q db.CoreConn) error {
			_, err := q.ExecContext(testCtx, "UPDATE turns SET status='failed', delivery=? WHERE id=? AND status='in_flight' AND run_id IS NULL AND claimed_from_queue=1", delivery, turn)
			return err
		}); err != nil {
			return false, err
		}
	}
	return f.closeErr == nil, f.closeErr
}
func (f *storeFakes) Delivered(_ context.Context, _ ports.BotID, turn ports.TurnID, rec stop.DeliveryRecord) error {
	f.delivered = append(f.delivered, string(turn)+"|"+rec.Stored)
	return nil
}
func (f *storeFakes) SettleLocked(context.Context, ports.BotID) error { return nil }
func (f *storeFakes) Uncommitted(run *string, turn, msg, delivery string, cause error) *ports.LcError {
	return &ports.LcError{Kind: ports.LcUncommitted, Body: map[string]any{"turn_id": turn, "message_id": msg, "delivery": delivery}}
}
func (f *storeFakes) UncommittedAnswer(db.Turn, string) *ports.LcError { return nil }
func (f *storeFakes) Begin(_ context.Context, _ ports.BotID, turn ports.TurnID, _ string) error {
	f.images = append(f.images, string(turn))
	return nil
}
func (f *storeFakes) PortMode() ports.Mode { return ports.ModeReplay }
func (f *storeFakes) Go(_ context.Context, _ string, fn func(context.Context)) {
	f.tasks = append(f.tasks, fn)
}
func (f *storeFakes) Wait() {}

func (f *storeFakes) runTasks() {
	tasks := f.tasks
	f.tasks = nil
	for _, fn := range tasks {
		fn(testCtx)
	}
}

type storeEnv struct {
	store *db.CoreStore
	path  string
	f     *storeFakes
	p     *Prompts
}

func newStoreEnv(t *testing.T, seed string) *storeEnv {
	t.Helper()
	store, path := shadowStore(t, baseSeed+seed)
	f := &storeFakes{}
	p, err := NewPrompts(StoreDeps{Store: store, Clock: &autoClock{}, Tasks: f, Emit: f, Turns: f, Owed: f, Images: f, Fast: true, KeepsQueued: neverKept})
	if err != nil {
		t.Fatal(err)
	}
	return &storeEnv{store: store, path: path, f: f, p: p}
}

func (e *storeEnv) raw(t *testing.T, stmts ...string) {
	t.Helper()
	conn, err := sql.Open("sqlite", "file:"+e.path+"?_pragma=busy_timeout(5000)")
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	conn.SetMaxOpenConns(1)
	for _, s := range stmts {
		if _, err := conn.Exec(s); err != nil {
			t.Fatal(s, err)
		}
	}
}

const queuedAt = "2026-09-30T13:28:31.333Z"
const firstAt = "2026-09-30T13:38:55.000Z"

var okRec = stop.DeliveryRecord{Stored: "ok", Verified: true}

func (e *storeEnv) turnWithPrompt(t *testing.T, id, conv, at, text string) {
	exec(t, e.store, "INSERT INTO turns (id, conversation_id, origin, status, delivery, created_at) VALUES (?,?,'web','queued','pending',?)", id, conv, at)
	exec(t, e.store, "INSERT INTO messages (id, conversation_id, turn_id, role, content, source, created_at) VALUES (?,?,?,'user',?,'web',?)", "m"+id, conv, id, text, at)
}

func (e *storeEnv) created(t *testing.T, msg string) string {
	return scalarString(t, e.store, "SELECT created_at FROM messages WHERE id='"+msg+"'")
}

func (e *storeEnv) pending(t *testing.T, turn string) int64 {
	return scalarInt(t, e.store, "SELECT restamp_pending FROM turns WHERE id='"+turn+"'")
}

func TestD3b2RestampSkipsAPIKeepsMissingDebtAndPreservesCLI(t *testing.T) {
	t.Parallel()
	e := newStoreEnv(t, "")
	e.turnWithPrompt(t, "t", "c", queuedAt, "fixture")
	exec(t, e.store, "UPDATE turns SET restamp_pending=1, delivered_at=? WHERE id='t'", firstAt)
	exec(t, e.store, "UPDATE bots SET kind='claude-api' WHERE id='b'")
	eq(t, e.p.restamp(testCtx, "t"), nil)
	eq(t, e.created(t, "mt"), queuedAt)
	eq(t, e.pending(t, "t"), int64(1))
	e.raw(t, "ALTER TABLE bots RENAME TO d3b2_hidden_bots")
	eq(t, e.p.restamp(testCtx, "t") != nil, true)
	e.raw(t, "ALTER TABLE d3b2_hidden_bots RENAME TO bots")
	exec(t, e.store, "UPDATE bots SET kind='claude' WHERE id='b'")
	eq(t, e.p.restamp(testCtx, "t"), nil)
	eq(t, e.created(t, "mt"), firstAt)
}

func TestD3b2MixedRestampScanPreservesAPIAndMissingWhileProcessingCLI(t *testing.T) {
	t.Parallel()
	e := newStoreEnv(t, `
INSERT INTO bots (id, project_id, name, kind, hook_token, created_at) VALUES ('api','p','api','claude-api','h2','t'),('cli','p','cli','claude','h3','t'),('gone','p','gone','claude','h4','t');
INSERT INTO conversations (id, bot_id, created_at) VALUES ('capi','api','t'),('ccli','cli','t'),('cgone','gone','t');`)
	rows := []string{"tapi", "tcli", "tgone"}
	for i, conv := range []string{"capi", "ccli", "cgone"} {
		e.turnWithPrompt(t, rows[i], conv, queuedAt, "fixture")
		exec(t, e.store, "UPDATE turns SET restamp_pending=1, delivered_at=? WHERE id=?", firstAt, rows[i])
	}
	e.raw(t, "PRAGMA foreign_keys=OFF", "DELETE FROM bots WHERE id='gone'")
	ctx := testCtx
	eq(t, e.p.restamp(ctx, "tcli"), nil)
	exec(t, e.store, "UPDATE messages SET created_at=? WHERE id='mtcli'", queuedAt)
	exec(t, e.store, "UPDATE turns SET restamp_pending=1 WHERE id='tcli'")
	eq(t, e.p.restamp(ctx, "tgone") != nil, true)
	e.raw(t, "ALTER TABLE bots RENAME TO d3b2_hidden_bots")
	for _, r := range rows {
		eq(t, e.p.restamp(ctx, r) != nil, true)
		eq(t, e.pending(t, r), int64(1))
		eq(t, e.created(t, "m"+r), queuedAt)
	}
	eq(t, e.p.RearmQueuedPromptRestamps(ctx) != nil, true)
	e.raw(t, "ALTER TABLE d3b2_hidden_bots RENAME TO bots")
	eq(t, e.p.RearmQueuedPromptRestamps(ctx) != nil, true)
	for _, r := range []string{"tapi", "tgone"} {
		eq(t, e.pending(t, r), int64(1))
		eq(t, e.created(t, "m"+r), queuedAt)
	}
	eq(t, e.pending(t, "tcli"), int64(0))
	eq(t, e.created(t, "mtcli"), firstAt)
}

func TestAPromptThatWaitedInTheQueueMovesToWhenItWasSent(t *testing.T) {
	t.Parallel()
	e := newStoreEnv(t, "")
	ctx := testCtx
	e.turnWithPrompt(t, "t1", "c", queuedAt, "daemon 通知")
	eq(t, e.p.MarkDelivery(ctx, "t1", okRec, firstAt), nil)
	eq(t, e.created(t, "mt1"), firstAt)
	eq(t, e.p.MarkDelivery(ctx, "t1", okRec, "2026-09-30T13:50:00.000Z"), nil)
	eq(t, e.created(t, "mt1"), firstAt)
	exec(t, e.store, "UPDATE turns SET status='failed' WHERE id='t1'")
	e.turnWithPrompt(t, "t2", "c", "2026-09-30T14:00:00.000Z", "一般送出")
	eq(t, e.p.MarkDelivery(ctx, "t2", okRec, "2026-09-30T14:00:00.600Z"), nil)
	eq(t, e.created(t, "mt2"), "2026-09-30T14:00:00.000Z")
}

func TestQueuedPromptRestampRetriesAfterATransientMessageUpdateFailure(t *testing.T) {
	t.Parallel()
	e := newStoreEnv(t, `CREATE TABLE issue_738_restamp_block (turn_id TEXT PRIMARY KEY);
CREATE TRIGGER issue_738_fail_restamp BEFORE UPDATE OF created_at ON messages
 WHEN EXISTS (SELECT 1 FROM issue_738_restamp_block WHERE turn_id = OLD.turn_id)
 BEGIN SELECT RAISE(ABORT, 'issue 738 injected restamp failure'); END;`)
	ctx := testCtx
	e.turnWithPrompt(t, "t", "c", queuedAt, "daemon 通知")
	exec(t, e.store, "INSERT INTO issue_738_restamp_block (turn_id) VALUES ('t')")
	eq(t, e.p.MarkDelivery(ctx, "t", okRec, firstAt), nil)
	eq(t, scalarString(t, e.store, "SELECT delivered_at FROM turns WHERE id='t'"), firstAt)
	eq(t, e.created(t, "mt"), queuedAt)
	eq(t, len(e.f.tasks), 1)
	exec(t, e.store, "DELETE FROM issue_738_restamp_block WHERE turn_id='t'")
	e.f.runTasks()
	eq(t, e.created(t, "mt"), firstAt)
	eq(t, e.p.MarkDelivery(ctx, "t", okRec, "2026-09-30T14:00:00.000Z"), nil)
	eq(t, e.created(t, "mt"), firstAt)
}

func TestQueuedPromptRestampWaitsForABusyWriterInsteadOfFailingOnUpgrade(t *testing.T) {
	t.Parallel()
	e := newStoreEnv(t, "")
	ctx := testCtx
	e.turnWithPrompt(t, "t", "c", queuedAt, "daemon 通知")
	eq(t, e.p.MarkDelivery(ctx, "t", okRec, firstAt), nil)
	exec(t, e.store, "UPDATE messages SET created_at=? WHERE id='mt'", queuedAt)
	exec(t, e.store, "UPDATE turns SET restamp_pending=1 WHERE id='t'")
	conn, err := sql.Open("sqlite", "file:"+e.path)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	writer, err := conn.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := writer.ExecContext(ctx, "BEGIN IMMEDIATE"); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		time.Sleep(400 * time.Millisecond)
		_, err := writer.ExecContext(ctx, "COMMIT")
		_ = writer.Close()
		done <- err
	}()
	eq(t, e.p.RearmQueuedPromptRestamps(ctx), nil)
	eq(t, <-done, nil)
	eq(t, e.created(t, "mt"), firstAt)
}

func TestQueuedPromptRestampKeepsDebtWhenBotLookupFails(t *testing.T) {
	t.Parallel()
	e := newStoreEnv(t, "")
	ctx := testCtx
	e.turnWithPrompt(t, "t", "c", queuedAt, "daemon 通知")
	eq(t, e.p.MarkDelivery(ctx, "t", okRec, firstAt), nil)
	exec(t, e.store, "UPDATE messages SET created_at=? WHERE id='mt'", queuedAt)
	exec(t, e.store, "UPDATE turns SET restamp_pending=1 WHERE id='t'")
	e.f.events = nil
	e.raw(t, "ALTER TABLE conversations RENAME TO hidden_conversations")
	eq(t, e.p.RearmQueuedPromptRestamps(ctx) != nil, true)
	eq(t, e.created(t, "mt"), queuedAt)
	eq(t, e.pending(t, "t"), int64(1))
	e.raw(t, "ALTER TABLE hidden_conversations RENAME TO conversations")
	eq(t, e.p.RearmQueuedPromptRestamps(ctx), nil)
	eq(t, e.created(t, "mt"), firstAt)
	eq(t, e.pending(t, "t"), int64(0))
	eq(t, len(e.f.events) > 0 && e.f.events[0].kind == "message_added" && e.f.events[0].payload["bot_id"] == "b", true)
	m, _ := e.f.events[0].payload["message"].(db.Message)
	eq(t, m.ID, "mt")
}

func TestConcurrentDeliveryEvidenceOnlyRestampsForTheFirstClaim(t *testing.T) {
	t.Parallel()
	e := newStoreEnv(t, "")
	ctx := testCtx
	e.turnWithPrompt(t, "t", "c", queuedAt, "daemon 通知")
	unverified, _ := deliveredRecord(true)
	submitted, _ := deliveredRecord(false)
	once := true
	e.p.beforeClaim = func(turn string) {
		if !once {
			return
		}
		once = false
		eq(t, e.p.MarkDelivery(ctx, turn, unverified, firstAt), nil)
	}
	eq(t, e.p.MarkDelivery(ctx, "t", submitted, "2026-09-30T13:39:02.000Z"), nil)
	eq(t, scalarString(t, e.store, "SELECT delivered_at FROM turns WHERE id='t'"), firstAt)
	eq(t, e.created(t, "mt"), firstAt)
	eq(t, scalarString(t, e.store, "SELECT delivery || '|' || delivery_verified || '|' || auto_resend FROM turns WHERE id='t'"), "ok|1|0")
}

func deliveredRecord(unverified bool) (stop.DeliveryRecord, bool) {
	if unverified {
		return stop.DeliveryRecord{Stored: "ok"}, true
	}
	return stop.DeliveryRecord{Stored: "ok", Verified: true}, true
}

func TestRetractingAnUnsentTurnWithAnAttachmentWithdrawsIt(t *testing.T) {
	t.Parallel()
	e := newStoreEnv(t, "INSERT INTO runs (id, bot_id, state, agent_status, started_at) VALUES ('r','b','running','idle','t');")
	exec(t, e.store, "INSERT INTO turns (id, conversation_id, run_id, origin, status, delivery, created_at) VALUES ('t','c','r','web','in_flight','pending','t')")
	exec(t, e.store, "INSERT INTO messages (id, conversation_id, turn_id, role, content, source, created_at) VALUES ('m','c','t','user','看圖','web','t')")
	exec(t, e.store, "INSERT INTO attachments (id, bot_id, name, mime, size, local_path, agent_path, host, message_id, created_at) VALUES ('a','b','x.png','image/png',1,'/x.png','/x.png','local','m','t')")
	out, un := e.p.RetractUnsentTurn(testCtx, "b", "t", "m")
	eq(t, out == Withdrawn && un == nil, true)
	eq(t, scalarInt(t, e.store, "SELECT COUNT(*) FROM turns"), int64(0))
	eq(t, scalarInt(t, e.store, "SELECT COUNT(*) FROM messages"), int64(0))
	eq(t, scalarInt(t, e.store, "SELECT COUNT(*) FROM attachments WHERE message_id IS NULL"), int64(1))
	eq(t, e.f.events[len(e.f.events)-1].kind, "resync")
}

type sweepNoFiles struct{ removed []string }

func (f *sweepNoFiles) Remove(_ context.Context, p string) error {
	f.removed = append(f.removed, p)
	return nil
}

type sweepLocalHosts struct{}

func (sweepLocalHosts) IsRemote(context.Context, string) bool      { return false }
func (sweepLocalHosts) Exec(context.Context, string, string) error { return nil }

func TestUnbindingAnOldAttachmentRestartsItsSweepClock(t *testing.T) {
	t.Parallel()
	e := newStoreEnv(t, "INSERT INTO runs (id, bot_id, state, agent_status, started_at) VALUES ('r','b','running','idle','t');")
	exec(t, e.store, "INSERT INTO turns (id, conversation_id, run_id, origin, status, delivery, created_at) VALUES ('t','c','r','web','in_flight','pending','t')")
	exec(t, e.store, "INSERT INTO messages (id, conversation_id, turn_id, role, content, source, created_at) VALUES ('m','c','t','user','看圖','web','t')")
	exec(t, e.store, "INSERT INTO attachments (id, bot_id, name, mime, size, local_path, agent_path, host, state, message_id, created_at) VALUES ('a','b','old.png','image/png',3,'/old.png','/old.png','local','ready','m',?)", db.IsoIn(-3*86400))
	out, un := e.p.RetractUnsentTurn(testCtx, "b", "t", "m")
	eq(t, out == Withdrawn && un == nil, true)
	files := &sweepNoFiles{}
	swept := attachsweep.SweepUnreferenced(testCtx, attachsweep.Deps{Store: e.store, Files: files, Hosts: sweepLocalHosts{}}, attachsweep.UnreferencedKeepSecs)
	eq(t, swept, 0)
	eq(t, len(files.removed), 0)
	eq(t, scalarString(t, e.store, "SELECT state FROM attachments WHERE id='a' AND message_id IS NULL"), "ready")
}

func TestATurnTheRunEndAlreadyFailedIsLeftAloneAndAnsweredLikeAResend(t *testing.T) {
	t.Parallel()
	e := newStoreEnv(t, "")
	exec(t, e.store, "INSERT INTO turns (id, conversation_id, origin, status, delivery, created_at) VALUES ('t','c','web','failed','failed','t')")
	exec(t, e.store, "INSERT INTO messages (id, conversation_id, turn_id, role, content, source, created_at) VALUES ('m','c','t','user','x','web','t'),('n','c','t','system','run ended','system','t')")
	out, un := e.p.RetractUnsentTurn(testCtx, "b", "t", "m")
	eq(t, out == AlreadySettled && un == nil, true)
	eq(t, scalarInt(t, e.store, "SELECT COUNT(*) FROM messages"), int64(2))
	ans, err := e.p.AnswerForTurnID(testCtx, "t")
	eq(t, err == nil && ans.MessageID == "m" && ans.Delivery == "failed", true, err)
}

func TestAnUnsentTurnThatCanNeitherBeWithdrawnNorFailedIsOwed(t *testing.T) {
	t.Parallel()
	e := newStoreEnv(t, "CREATE TRIGGER no_delete BEFORE DELETE ON turns BEGIN SELECT RAISE(ABORT, 'disk'); END;")
	exec(t, e.store, "INSERT INTO turns (id, conversation_id, origin, status, delivery, created_at) VALUES ('t','c','web','in_flight','pending','t')")
	e.f.closeErr = errors.New("still down")
	_, un := e.p.RetractUnsentTurn(testCtx, "b", "t", "m")
	eq(t, un != nil && un.Owed != nil, true)
	eq(t, len(e.f.closed) == 1 && e.f.closed[0] == "t|failed|"+unretractedNote, true)
	lc := e.p.Answer(un, "r", "t", "m", "x")
	eq(t, lc.Kind, ports.LcUncommitted)
	e.f.closeErr = nil
	_, un = e.p.RetractUnsentTurn(testCtx, "b", "t", "m")
	eq(t, e.p.Answer(un, "r", "t", "m", "x").Kind, ports.LcUpstream)
}

func TestAnswerForTurnReportsQueuedAndUnverified(t *testing.T) {
	t.Parallel()
	e := newStoreEnv(t, "")
	exec(t, e.store, "INSERT INTO turns (id, conversation_id, origin, status, delivery, delivery_verified, created_at) VALUES ('q','c','web','queued','pending',0,'t'),('u','c','web','in_flight','ok',0,'t')")
	a, _ := e.p.AnswerForTurnID(testCtx, "q")
	eq(t, a.Delivery, "queued")
	a, _ = e.p.AnswerForTurnID(testCtx, "u")
	eq(t, a.Delivery, "unverified")
	_, err := e.p.AnswerForTurnID(testCtx, "gone")
	eq(t, err != nil, true)
}

func TestAQueueInsertThatReallyFailsIsNotReportedAsAlreadyQueued(t *testing.T) {
	t.Parallel()
	e := newStoreEnv(t, "CREATE TRIGGER no_queue BEFORE INSERT ON turns WHEN NEW.client_request_id = 'boom' BEGIN SELECT RAISE(ABORT, 'disk full'); END;")
	ctx := testCtx
	_, err := e.p.QueueForNextTurn(ctx, "c", "b", "x", "x", "boom", UserRelay(nil))
	var lc *ports.LcError
	eq(t, errors.As(err, &lc) && lc.Kind == ports.LcUpstream, true, err)
	out, err := e.p.QueueForNextTurn(ctx, "c", "b", "first", "first", "r1", UserRelay(nil))
	eq(t, err == nil && out.Delivery == "queued", true, err)
	eq(t, len(e.f.images) == 1 && len(e.f.changed) == 1, true)
	for _, crid := range []string{"r2", "r2b"} {
		_, err = e.p.QueueForNextTurn(ctx, "c", "b", "second", "second", crid, UserRelay(nil))
		eq(t, err == nil, true, err)
	}
	_, err = e.p.QueueForNextTurn(ctx, "c", "b", "fourth", "fourth", "r2c", UserRelay(nil))
	body := slotTakenBody(t, err)
	eq(t, body["turn_id"], any(out.TurnID))
	eq(t, body["queued"], any(int64(3)))
	out, err = e.p.QueueForNextTurn(ctx, "c", "b", "relay", "relay", "r3", TrustedRelay(strPtr("other")))
	eq(t, err == nil, true, err)
	eq(t, scalarString(t, e.store, "SELECT queue_class FROM turns WHERE id='"+out.TurnID+"'"), "relay")
	_, err = e.p.QueueForNextTurn(ctx, "c", "b", "relay", "relay", "r4", TrustedRelay(strPtr("other")))
	eq(t, conflictReason(t, err), "a turn is already queued for this bot", "其他線仍各一則")
}

func strPtr(s string) *string { return &s }

func TestCheckSameTextRefusesADifferentTextUnderTheSameRequestID(t *testing.T) {
	t.Parallel()
	e := newStoreEnv(t, "")
	exec(t, e.store, "INSERT INTO turns (id, conversation_id, origin, status, delivery, created_at) VALUES ('t','c','web','in_flight','ok','t')")
	exec(t, e.store, "INSERT INTO messages (id, conversation_id, turn_id, role, content, source, created_at) VALUES ('m','c','t','user','原文','web','t')")
	turn := db.Turn{ID: "t"}
	eq(t, e.p.CheckSameText(testCtx, turn, "原文", nil), nil)
	eq(t, conflictReason(t, e.p.CheckSameText(testCtx, turn, "改過", nil)), "text_mismatch")
	q := `{"q":1}`
	eq(t, e.p.CheckSameText(testCtx, turn, "原文", &q) != nil, true)
}

func TestNotAttemptedErrorSplitsRetryableFromUnprovable(t *testing.T) {
	t.Parallel()
	e := NotAttemptedError("r", "composer_busy", true)
	eq(t, e.Kind == ports.LcConflict && e.Body["reason"] == "composer_busy" && e.Body["sent"] == false, true)
	e = NotAttemptedError("r", "no_proof", false)
	eq(t, e.Kind == ports.LcUnprocessable && e.Body["error"] == "delivery_unprovable", true)
}

type fakeMaint struct {
	held       *ports.WindowHeld
	unreadable *ports.WindowUnreadable
	err        error
}

func (m fakeMaint) PortMode() ports.Mode { return ports.ModeReplay }
func (m fakeMaint) WindowHeld(context.Context) (*ports.WindowHeld, *ports.WindowUnreadable, error) {
	return m.held, m.unreadable, m.err
}

func TestMaintenanceRefusalFencesGatedButNotControlPlane(t *testing.T) {
	t.Parallel()
	ctx := testCtx
	eq(t, MaintenanceRefusal(ctx, fakeMaint{}, AdmissionGated) == nil, true)
	held := fakeMaint{held: &ports.WindowHeld{Resource: "restart", Owner: "agm", Fence: 3, ExpiresAt: "2999-01-01T00:00:00.000Z"}}
	r := MaintenanceRefusal(ctx, held, AdmissionGated)
	eq(t, r.Kind == ports.LcConflict && r.Body["reason"] == "maintenance_window" && r.Body["held_by"] == "agm", true)
	eq(t, MaintenanceRefusal(ctx, held, AdmissionControlPlane) == nil, true)
	r = MaintenanceRefusal(ctx, fakeMaint{unreadable: &ports.WindowUnreadable{Resource: "restart"}}, AdmissionGated)
	eq(t, r.Kind == ports.LcUnavailable && r.Body["reason"] == "maintenance_state_unavailable", true)
	r = MaintenanceRefusal(ctx, fakeMaint{err: errors.New("x")}, AdmissionGated)
	eq(t, r.Kind, ports.LcUnavailable)
	r = MaintenanceRefusal(ctx, nil, AdmissionGated)
	eq(t, r.Kind, ports.LcUnavailable)
	r = MaintenanceRefusal(ctx, fakeMaint{held: &ports.WindowHeld{Resource: herdrUpdateRes}}, AdmissionGated)
	eq(t, r.Body["reason"], "herdr_updating")
}

func TestNewPromptsRefusesNilDeps(t *testing.T) {
	t.Parallel()
	_, err := NewPrompts(StoreDeps{})
	eq(t, errors.Is(err, ErrMissingDeps), true)
}
