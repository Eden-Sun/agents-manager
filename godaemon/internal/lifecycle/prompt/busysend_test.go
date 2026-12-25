package prompt

import (
	"context"
	"database/sql"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisor/store"
)

type busyFakes struct {
	ingested []string
	bindErr  error
	agm      map[string]bool
}

func (f *busyFakes) IngestUserPrompt(_ context.Context, _ RelaySrc, _ ports.BotID, msgID, _, _ string) {
	f.ingested = append(f.ingested, msgID)
}
func (f *busyFakes) BindTx(ctx context.Context, q db.CoreConn, msgID string, files []Attachment) error {
	if f.bindErr != nil {
		return f.bindErr
	}
	for _, a := range files {
		res, err := q.ExecContext(ctx, "UPDATE attachments SET message_id = ? WHERE id = ? AND state = 'ready'", msgID, a.ID)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n != 1 {
			return errors.New("attachment `" + a.ID + "` is missing or not ready")
		}
	}
	return nil
}
func (f *busyFakes) OwnsBot(_ context.Context, b db.Bot) (bool, error) { return f.agm[b.ID], nil }

type busyEnv struct {
	store *db.CoreStore
	path  string
	sf    *storeFakes
	f     *busyFakes
	b     *BusySender
}

func newBusyEnv(t *testing.T, seed ...string) *busyEnv {
	t.Helper()
	st, path := shadowStore(t, baseSeed+joinSeed(seed))
	sf := &storeFakes{}
	p, err := NewPrompts(StoreDeps{Store: st, Clock: &autoClock{}, Tasks: sf, Emit: sf, Turns: sf, Owed: sf, Images: sf, Fast: true, KeepsQueued: neverKept})
	if err != nil {
		t.Fatal(err)
	}
	f := &busyFakes{agm: map[string]bool{}}
	b, err := NewBusySender(BusySendDeps{Store: st, Prompts: p, Ledger: f, Attach: f, Owned: f})
	if err != nil {
		t.Fatal(err)
	}
	return &busyEnv{store: st, path: path, sf: sf, f: f, b: b}
}

func joinSeed(s []string) string {
	out := ""
	for _, x := range s {
		out += x
	}
	return out
}

func (e *busyEnv) admit(text, crid string) (ports.PromptOut, error) {
	return e.b.QueueAwaitingIdle(testCtx, "c", "b", text, text, crid, TrustedRelay(nil), nil)
}

func (e *busyEnv) notice(text, crid string) (ports.PromptOut, error) {
	from := "daemon"
	return e.b.QueueAwaitingIdle(testCtx, "c", "b", text, text, crid, DaemonNoticeRelay(&from), nil)
}

func (e *busyEnv) queued(t *testing.T) int64 {
	return scalarInt(t, e.store, "SELECT COUNT(*) FROM turns WHERE conversation_id='c' AND status='queued'")
}

func (e *busyEnv) head(t *testing.T) string {
	t.Helper()
	var turn *db.Turn
	if err := e.store.Read(func(q db.CoreConn) (err error) {
		turn, err = db.QueuedTurn(testCtx, q, "c")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if turn == nil {
		return ""
	}
	return turn.ID
}

func (e *busyEnv) fakeRun(t *testing.T) {
	exec(t, e.store, "INSERT INTO runs (id, bot_id, state, agent_status, pane_id, herdr_session, started_at) VALUES ('r','b','running','idle','pane','test','2026-01-01T00:00:00.000Z')")
}

func (e *busyEnv) quiet(t *testing.T, resource string) bool {
	t.Helper()
	l, err := store.AcquireLease(testCtx, e.store, store.AcquireLeaseRequest{Resource: resource, Owner: "runner", ExpiresAt: db.IsoIn(600), QuietDelivery: true, Detail: map[string]any{}})
	if err != nil {
		t.Fatal(err)
	}
	return l != nil
}

func slotTakenBody(t *testing.T, err error) map[string]any {
	t.Helper()
	eq(t, conflictReason(t, err), queueSlotTaken)
	return lcBody(t, err)
}

func TestAnUnrelatedWriterBetweenTheSlotReadAndTheInsertDoesNotRefuseThePrompt(t *testing.T) {
	t.Parallel()
	e := newBusyEnv(t)
	var done sync.WaitGroup
	var committedEarly bool
	var foreignErr error
	e.b.afterSlotRead = func(string) {
		finished := make(chan struct{})
		done.Add(1)
		go func() {
			defer done.Done()
			defer close(finished)
			conn, err := sql.Open("sqlite", "file:"+e.path+"?_pragma=busy_timeout(10000)")
			if err != nil {
				foreignErr = err
				return
			}
			defer conn.Close()
			_, foreignErr = conn.Exec("UPDATE bots SET name='other-writer' WHERE id='b'")
		}()
		select {
		case <-finished:
			committedEarly = true
		case <-time.After(100 * time.Millisecond):
		}
	}
	out, err := e.admit("稍後送出", "busy-831-1")
	if err != nil {
		t.Fatal(err)
	}
	done.Wait()
	eq(t, foreignErr, nil)
	eq(t, committedEarly, false, "寫鎖從讀槽就拿著，另一個 writer 要等")
	eq(t, out.Delivery, "queued")
	eq(t, scalarInt(t, e.store, "SELECT COUNT(*) FROM turns WHERE conversation_id='c' AND status='queued' AND awaits_idle=1"), int64(1))
	eq(t, scalarInt(t, e.store, "SELECT COUNT(*) FROM messages m JOIN turns t ON t.id=m.turn_id WHERE t.conversation_id='c' AND t.awaits_idle=1 AND m.role='user'"), int64(1))
}

func TestAUserPromptQueuesBehindNothingWhenADaemonNoticeHoldsTheQueue(t *testing.T) {
	t.Parallel()
	e := newBusyEnv(t)
	notice, err := e.notice("子 agent 完成了", "child-done:c1:t1")
	if err != nil {
		t.Fatal(err)
	}
	user, err := e.admit("使用者的一句", "busy-1685-user")
	if err != nil {
		t.Fatal(err)
	}
	eq(t, e.queued(t), int64(2))
	eq(t, e.head(t), user.TurnID, "使用者那一句先送")
	for _, crid := range []string{"busy-1685-user-2", "busy-1685-user-3"} {
		if _, err := e.admit("再一句", crid); err != nil {
			t.Fatal(err)
		}
	}
	_, err = e.admit("第四句", "busy-1685-user-4")
	b := slotTakenBody(t, err)
	eq(t, b["turn_id"], any(user.TurnID))
	eq(t, b["holder"].(map[string]any)["kind"], any("user"))
	eq(t, b["limit"], any(int64(3)))
	eq(t, b["queued"], any(int64(3)))
	eq(t, e.queued(t), int64(4))
	eq(t, notice.Delivery, "queued")
}

func TestADaemonNoticeQueuesBehindAUserPromptAndTheDaemonSlotStillTakesOne(t *testing.T) {
	t.Parallel()
	e := newBusyEnv(t)
	user, err := e.admit("先排的使用者", "busy-1685-u")
	if err != nil {
		t.Fatal(err)
	}
	alert, err := e.notice("子 agent 卡住了", "child-blocked:c2:q1")
	if err != nil {
		t.Fatal(err)
	}
	eq(t, e.queued(t), int64(2))
	eq(t, e.head(t), user.TurnID)
	_, err = e.notice("又一則通知", "resume-nudge:01RUN")
	b := slotTakenBody(t, err)
	eq(t, b["turn_id"], any(alert.TurnID))
	eq(t, b["holder"].(map[string]any)["kind"], any("daemon"))
}

func TestAQueuedDaemonNoticeSurvivesTheUserLineBeingClaimedAndIsNextInLine(t *testing.T) {
	t.Parallel()
	e := newBusyEnv(t)
	notice, _ := e.notice("子 agent 完成了", "child-done:c3:t3")
	user, _ := e.admit("使用者的一句", "busy-1685-survive-u")
	var projected *db.Turn
	if err := e.store.Read(func(q db.CoreConn) (err error) {
		projected, err = db.QueuedTurnForBot(testCtx, q, "b")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	eq(t, projected != nil && projected.ID == user.TurnID, true, "web 的 queued_turn 是使用者自己那一句")
	e.fakeRun(t)
	exec(t, e.store, "UPDATE turns SET status='in_flight', run_id='r' WHERE id=?", user.TurnID)
	eq(t, e.head(t), notice.TurnID)
	eq(t, e.queued(t), int64(1))
}

func TestWithdrawingTheNoticeLeavesTheUserLineQueuedAtTheHead(t *testing.T) {
	t.Parallel()
	e := newBusyEnv(t)
	notice, _ := e.notice("子 agent 完成了", "child-done:c4:t4")
	user, _ := e.admit("使用者的一句", "busy-1685-withdraw-u")
	exec(t, e.store, "UPDATE turns SET status='failed', delivery='failed', completed_at='2026-01-01T00:00:00.000Z' WHERE id=?", notice.TurnID)
	eq(t, e.queued(t), int64(1))
	eq(t, e.head(t), user.TurnID)
}

func TestTheDeliveryCriticalPredicateAndQuietLeaseHoldWithTwoQueuedRows(t *testing.T) {
	t.Parallel()
	e := newBusyEnv(t)
	notice, _ := e.notice("子 agent 完成了", "child-done:c5:t5")
	user, _ := e.admit("使用者的一句", "busy-1685-critical-u")
	e.fakeRun(t)
	eq(t, e.quiet(t, "restart"), false, "任一條槽排著就拿不到 quiet 窗口")
	exec(t, e.store, "UPDATE turns SET status='failed', delivery='failed', completed_at='2026-01-01T00:00:00.000Z' WHERE id=?", notice.TurnID)
	eq(t, e.quiet(t, "restart"), false, "只剩使用者那條也照擋")
	exec(t, e.store, "UPDATE turns SET status='failed', delivery='failed', completed_at='2026-01-01T00:00:00.000Z' WHERE id=?", user.TurnID)
	eq(t, e.quiet(t, "restart"), true)
}

func TestAQueuedPromptHeldByQuotaIsNotDeliveryCriticalUntilTheHoldLapses(t *testing.T) {
	t.Parallel()
	e := newBusyEnv(t)
	user, _ := e.admit("額度暫扣中的一句", "held-2223-u")
	e.fakeRun(t)
	hold := func(v any) { exec(t, e.store, "UPDATE turns SET quota_hold=? WHERE id=?", v, user.TurnID) }
	eq(t, e.quiet(t, "held-a"), false, "沒有暫扣：照舊是臨界區")
	hold(`{"message":"usage limit","until":"` + db.IsoIn(3600) + `"}`)
	eq(t, e.quiet(t, "held-b"), true, "有效暫扣不算臨界區")
	hold(`{"message":"usage limit","until":"` + db.IsoIn(-60) + `"}`)
	eq(t, e.quiet(t, "held-c"), false, "暫扣過期：回到臨界區")
	hold(`{"message":"credits used up"}`)
	eq(t, e.quiet(t, "held-d"), true, "沒寫 until 的暫扣同樣不算")
	hold("not json")
	eq(t, e.quiet(t, "held-e"), false, "解不開就當臨界區")
	hold(nil)
	eq(t, e.quiet(t, "held-f"), false)
	hold(`{"message":"usage limit","until":"` + db.IsoIn(3600) + `"}`)
	exec(t, e.store, "UPDATE turns SET status='in_flight', delivery='pending', run_id='r' WHERE id=?", user.TurnID)
	eq(t, e.quiet(t, "held-g"), false, "in_flight＋pending 照算")
}

func TestTwoRequestsRacingForTheLastPlaceLetOnlyOneIn(t *testing.T) {
	t.Parallel()
	e := newBusyEnv(t)
	oldest, err := e.admit("第一則", "busy-831-1st")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.admit("第二則", "busy-831-2nd"); err != nil {
		t.Fatal(err)
	}
	var second sync.WaitGroup
	var secondErr error
	e.b.afterSlotRead = func(string) {
		e.b.afterSlotRead = nil
		second.Add(1)
		go func() {
			defer second.Done()
			_, secondErr = e.admit("再一則", "busy-831-b")
		}()
	}
	if _, err := e.admit("先到的", "busy-831-a"); err != nil {
		t.Fatal(err)
	}
	second.Wait()
	b := slotTakenBody(t, secondErr)
	eq(t, b["turn_id"], any(oldest.TurnID))
	eq(t, b["queued"], any(int64(3)))
	eq(t, e.queued(t), int64(3))
}

func TestTheSlotHolderSaysWhoHoldsIt(t *testing.T) {
	t.Parallel()
	e := newBusyEnv(t, "INSERT INTO bots (id, project_id, name, kind, hook_token, created_at) VALUES ('agm','p','agm-bot','claude','h2','t'),('kid','p','kid-bot','claude','h3','t');")
	e.f.agm["agm"] = true
	ctx := testCtx
	for _, tc := range []struct {
		crid  string
		relay RelaySrc
		want  map[string]any
	}{
		{"a", RelaySrc{From: strPtr("agm"), QueueClass: ports.QueueClassRelay}, map[string]any{"kind": "agm", "bot_id": "agm", "bot_name": "agm-bot"}},
		{"k", RelaySrc{From: strPtr("kid"), QueueClass: ports.QueueClassRelay}, map[string]any{"kind": "bot", "bot_id": "kid", "bot_name": "kid-bot"}},
		{"u", RelaySrc{From: strPtr("agm"), Unverified: true, QueueClass: ports.QueueClassRelay}, map[string]any{"kind": "bot"}},
		{"g", RelaySrc{From: strPtr("ghost"), QueueClass: ports.QueueClassRelay}, map[string]any{"kind": "bot", "bot_id": "ghost"}},
	} {
		exec(t, e.store, "DELETE FROM messages")
		exec(t, e.store, "DELETE FROM turns")
		if _, err := e.b.QueueAwaitingIdle(ctx, "c", "b", "x", "x", tc.crid, tc.relay, nil); err != nil {
			t.Fatal(err)
		}
		err := e.b.RefuseIfSlotTaken(ctx, "c", ports.QueueClassRelay)
		got := slotTakenBody(t, err)["holder"].(map[string]any)
		eq(t, len(got), len(tc.want), got)
		for k, v := range tc.want {
			eq(t, got[k], any(v), tc.crid, k)
		}
	}
	exec(t, e.store, "UPDATE turns SET awaits_start=1")
	eq(t, slotTakenBody(t, e.b.RefuseIfSlotTaken(ctx, "c", ports.QueueClassRelay))["holder"].(map[string]any)["kind"], any("start"))
	eq(t, e.b.RefuseIfSlotTaken(ctx, "c", ports.QueueClassUser), error(nil))
}

func TestABusyAdmissionWhoseAttachmentCannotBindLeavesNothingQueued(t *testing.T) {
	t.Parallel()
	e := newBusyEnv(t)
	e.f.bindErr = errors.New("attachment `x` is missing or not ready")
	_, err := e.b.QueueAwaitingIdle(testCtx, "c", "b", "look", "look", "bind-1", TrustedRelay(nil), []Attachment{{ID: "x"}})
	eq(t, lcKind(err), ports.LcUpstream, err)
	eq(t, e.queued(t), int64(0))
	eq(t, len(e.sf.events)+len(e.f.ingested), 0)
}

func TestABusyAdmissionPublishesIngestsAndAnnounces(t *testing.T) {
	t.Parallel()
	e := newBusyEnv(t)
	out, err := e.admit("hello", "pub-1")
	if err != nil {
		t.Fatal(err)
	}
	eq(t, len(e.sf.events) == 1 && e.sf.events[0].kind == "message_added", true, e.sf.events)
	eq(t, len(e.f.ingested) == 1 && e.f.ingested[0] == out.MessageID, true)
	eq(t, len(e.sf.changed) == 1 && e.sf.changed[0] == out.TurnID, true)
	eq(t, scalarString(t, e.store, "SELECT queue_class || '|' || awaits_idle || '|' || IFNULL(run_id,'-') FROM turns WHERE id=?", out.TurnID), "user|1|-")
}

func TestNewBusySenderRefusesNilDeps(t *testing.T) {
	t.Parallel()
	_, err := NewBusySender(BusySendDeps{})
	eq(t, errors.Is(err, ErrMissingDeps), true)
}

func withRealBusy(t *testing.T, e *orchEnv) *busyFakes {
	t.Helper()
	f := &busyFakes{agm: map[string]bool{}}
	b, err := NewBusySender(BusySendDeps{Store: e.store, Prompts: e.o.d.Prompts, Ledger: f, Attach: f, Owned: f})
	if err != nil {
		t.Fatal(err)
	}
	e.o.d.Busy = b
	return f
}

func TestAnExternalChildDonePrefixStillOccupiesTheUserQueueSlot(t *testing.T) {
	t.Parallel()
	e := newOrchEnv(t, "codex")
	withRealBusy(t, e)
	e.busy(t)
	spoofed, err := e.o.PromptFromAPIQueueIfBusy(bg(), "b", "使用者的一句", "child-done:user-controlled", nil, TrustedRelay(nil), false, nil)
	if err != nil {
		t.Fatal(err)
	}
	eq(t, spoofed.Delivery, "queued")
	eq(t, scalarString(t, e.store, "SELECT queue_class FROM turns WHERE id=?", spoofed.TurnID), string(ports.QueueClassUser))
	for _, crid := range []string{"user-second", "user-third"} {
		if _, err := e.o.PromptFromAPIQueueIfBusy(bg(), "b", "使用者再一句", crid, nil, TrustedRelay(nil), false, nil); err != nil {
			t.Fatal(err)
		}
	}
	_, err = e.o.PromptFromAPIQueueIfBusy(bg(), "b", "使用者第四句", "user-fourth", nil, TrustedRelay(nil), false, nil)
	eq(t, slotTakenBody(t, err)["turn_id"], any(spoofed.TurnID), err)
	eq(t, scalarInt(t, e.store, "SELECT COUNT(*) FROM turns WHERE conversation_id='c' AND status='queued'"), int64(3))
}

func TestAnAgmOrBotRelayDoesNotOccupyTheUserQueueSlot(t *testing.T) {
	t.Parallel()
	for _, tc := range [][2]string{{"agm-bot", "dispatch-1"}, {"child-bot", "relay-1"}} {
		e := newOrchEnv(t, "codex")
		withRealBusy(t, e)
		e.busy(t)
		from := tc[0]
		relay, err := e.o.PromptRelayedQueueable(bg(), "b", "自動轉送", tc[1], &from, ports.QueueClassRelay)
		if err != nil {
			t.Fatal(err)
		}
		exec(t, e.store, "UPDATE turns SET created_at='0001-01-01T00:00:00.000Z' WHERE id=?", relay.TurnID)
		user, err := e.o.PromptFromAPIQueueIfBusy(bg(), "b", "使用者的一句", "user-while-relay-queued", nil, TrustedRelay(nil), false, nil)
		if err != nil {
			t.Fatal(err)
		}
		eq(t, scalarInt(t, e.store, "SELECT COUNT(*) FROM turns WHERE conversation_id='c' AND status='queued'"), int64(2))
		var head, forBot *db.Turn
		if err := e.store.Read(func(q db.CoreConn) (err error) {
			if head, err = db.QueuedTurn(bg(), q, "c"); err != nil {
				return err
			}
			forBot, err = db.QueuedTurnForBot(bg(), q, "b")
			return err
		}); err != nil {
			t.Fatal(err)
		}
		eq(t, head.ID, user.TurnID, "使用者先送")
		eq(t, forBot.ID, user.TurnID)
		eq(t, user.TurnID != relay.TurnID, true)
	}
}
