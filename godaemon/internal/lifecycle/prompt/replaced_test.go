package prompt

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/herdr"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/delivery"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/queue"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/stop"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

const sameTime = "2026-01-01T00:00:01.000Z"

const threeEqual = "INSERT INTO turns (id, conversation_id, origin, status, delivery, client_request_id, queue_class, created_at, prompt_text, awaits_idle) VALUES " +
	"('qa','c','web','queued','pending','ra','user','" + sameTime + "','A',1),('qb','c','web','queued','pending','rb','user','" + sameTime + "','B',1),('qc','c','web','queued','pending','rc','user','" + sameTime + "','C',1);" +
	"INSERT INTO messages (id, conversation_id, turn_id, role, content, source, created_at) VALUES ('ma','c','qa','user','A','web','" + sameTime + "'),('mb','c','qb','user','B','web','" + sameTime + "'),('mc','c','qc','user','C','web','" + sameTime + "');" +
	"INSERT INTO attachments (id, bot_id, name, mime, size, local_path, agent_path, host, message_id, created_at) VALUES ('att','b','a.png','image/png',1,'/x','/x','local','mb','" + sameTime + "');"

type bindingAttach struct {
	*orchFakes
	store *db.CoreStore
}

func (a bindingAttach) Bind(ctx context.Context, msgID string, _ []Attachment) error {
	return a.store.Write(ctx, func(q db.CoreConn) error {
		_, err := q.ExecContext(ctx, "UPDATE attachments SET message_id=? WHERE id='att'", msgID)
		return err
	})
}

type crash struct{}

func crashing(t *testing.T, fn func()) {
	t.Helper()
	defer func() {
		if r := recover(); r != (crash{}) {
			t.Fatal("no crash", r)
		}
	}()
	fn()
}

func (e *orchEnv) row(t *testing.T, id string) string {
	t.Helper()
	return scalarString(t, e.store, "SELECT status || '/' || delivery || '/' || created_at FROM turns WHERE id=?", id)
}

func (e *orchEnv) untouchedOrder(t *testing.T) {
	t.Helper()
	eq(t, e.userQueue(t), "A,B,C")
	eq(t, e.row(t, "qb"), "queued/pending/"+sameTime)
	eq(t, scalarString(t, e.store, "SELECT client_request_id FROM turns WHERE id='qb'"), "rb")
	eq(t, scalarInt(t, e.store, "SELECT COUNT(*) FROM messages WHERE turn_id='qb'"), int64(1))
	eq(t, scalarInt(t, e.store, "SELECT COUNT(*) FROM turns WHERE client_request_id LIKE 'queued-send-now:%'"), int64(0))
	eq(t, scalarInt(t, e.store, "SELECT COUNT(*) FROM codex_steers"), int64(0))
	eq(t, scalarString(t, e.store, "SELECT IFNULL(message_id,'-') FROM attachments WHERE id='att'"), "mb")
}

func (e *orchEnv) refusedInPlace(t *testing.T, err error) {
	t.Helper()
	body := lcBody(t, err)
	eq(t, conflictReason(t, err), sendNowFailed, err)
	eq(t, body["requeued"], any(true), body)
	eq(t, body["requeued_turn_id"], any("qb"), body)
	e.untouchedOrder(t)
}

func newReplacing(t *testing.T) *snEnv {
	t.Helper()
	e := newSendNowEnv(t, threeEqual)
	e.o.d.Attach = bindingAttach{e.f, e.store}
	e.busy(t)
	return e
}

func TestARefusedSendNowKeepsEqualTimestampsInOrder(t *testing.T) {
	t.Parallel()
	for name, refuse := range map[string]func(*snEnv){
		"before anything is written": func(e *snEnv) { e.f.resumeWait = 3e9 },
		"nothing could be prepared": func(e *snEnv) {
			e.sn.refused = &queue.Delivered{Kind: queue.NotAttempted, Reason: "pane_typed_unwritable", Retry: true}
		},
		"herdr refused the text": func(e *snEnv) { e.sn.typingErr = &herdr.HerdrError{Code: "refused", Message: "no"} },
		"a maintenance window opened": func(e *snEnv) {
			e.f.windows = []window{{}, {held: &ports.WindowHeld{}}}
		},
	} {
		t.Run(name, func(t *testing.T) {
			e := newReplacing(t)
			refuse(e)
			exec(t, e.store, "UPDATE messages SET attachments_json='[{\"id\":\"att\"}]' WHERE id='mb'")
			for range 2 {
				_, err := e.o.SendQueuedTurnNow(bg(), "qb", "r")
				e.refusedInPlace(t, err)
				if name == "a maintenance window opened" {
					e.f.windows = []window{{}, {held: &ports.WindowHeld{}}}
				}
			}
			eq(t, e.sn.presses, 0)
			e.runningUntouched(t)
		})
	}
}

func TestADaemonThatDiesDuringASendNowNeitherLosesNorRepeatsTheMessage(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, original, note string
		arm                  func(*snEnv)
	}{
		{"before the replacement is written", "queued/pending/" + sameTime, "", func(e *snEnv) { e.o.beforeTurnCommit = func(string) { panic(crash{}) } }},
		{"after it is written, nothing typed", "failed/failed/" + sameTime, queuedSendNowNote, func(e *snEnv) { e.o.beforeTyping = func(string) { panic(crash{}) } }},
		{"after typing and the key", "failed/failed/" + sameTime, queuedSendNowNote, func(e *snEnv) { e.sn.onConfirm = func() { panic(crash{}) } }},
		{"after the send, before its record", "failed/failed/" + sameTime, queuedSendNowNote, func(e *snEnv) { e.o.d.Owed = crashingOwed{storeFakes: e.sf, delivered: true} }},
		{"after its record, before the original is closed", "failed/failed/" + sameTime, queuedSendNowNote, func(e *snEnv) { e.o.d.Owed = crashingOwed{storeFakes: e.sf} }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newReplacing(t)
			tc.arm(e)
			crashing(t, func() { _, _ = e.o.SendQueuedTurnNow(bg(), "qb", "r") })
			typed := e.sn.typed
			for range 2 {
				eq(t, e.stop.AdoptUnboundSendNows(bg(), db.Now()), true)
			}
			eq(t, e.row(t, "qb"), tc.original)
			eq(t, e.notes(t, "qb"), tc.note)
			want := "A,C"
			if tc.note == "" {
				want = "A,B,C"
			} else {
				eq(t, scalarString(t, e.store, "SELECT m.content FROM messages m JOIN turns t ON t.id=m.turn_id WHERE t.client_request_id='queued-send-now:qb' AND m.role='user'"), "B", "內文留在新的那一則")
			}
			eq(t, e.userQueue(t), want)
			eq(t, e.sn.typed, typed)
		})
	}
}

type crashingOwed struct {
	*storeFakes
	delivered bool
}

func (o crashingOwed) Delivered(ctx context.Context, bot ports.BotID, turn ports.TurnID, rec stop.DeliveryRecord) error {
	if o.delivered {
		panic(crash{})
	}
	return o.storeFakes.Delivered(ctx, bot, turn, rec)
}

func (o crashingOwed) Closed(context.Context, ports.BotID, ports.TurnID, string, string) (bool, error) {
	panic(crash{})
}

type crashingSupplement struct{ *steerFakes }

func (crashingSupplement) InsertSupplement(context.Context, string, db.Turn, string, RelaySrc) (db.Message, error) {
	panic(crash{})
}

func newReplacingSteer(t *testing.T) (*steerEnv, *stop.Service) {
	t.Helper()
	e := newClaudeSteer(t)
	exec(t, e.store, threeEqual)
	return e, newSendNowEnvStop(t, e.orchEnv)
}

func TestARefusedSteerKeepsEqualTimestampsInOrder(t *testing.T) {
	t.Parallel()
	e, _ := newReplacingSteer(t)
	e.sf.result = delivery.Delivered{Kind: delivery.NotAttempted, Reason: "composer_busy", Retry: true}
	for range 2 {
		_, err := e.o.SendQueuedTurnNow(bg(), "qb", "r")
		e.refusedInPlace(t, err)
	}
	e.running(t)
	e.sf.result = delivery.Delivered{Kind: delivery.Submitted}
	out, err := e.o.SendQueuedTurnNow(bg(), "qb", "r")
	if err != nil {
		t.Fatal(err)
	}
	eq(t, out.TurnID, "busy")
	eq(t, e.userQueue(t), "A,C")
	eq(t, e.row(t, "qb"), "failed/failed/"+sameTime)
}

func TestARefusedSteerThatCannotBePutBackIsNeverSentAgain(t *testing.T) {
	t.Parallel()
	e, _ := newReplacingSteer(t)
	(&storeEnv{path: e.path}).raw(t, "CREATE TRIGGER no_put_back BEFORE UPDATE OF status ON turns WHEN OLD.status='in_flight' AND NEW.status='queued' BEGIN SELECT RAISE(ABORT,'injected'); END")
	e.sf.result = delivery.Delivered{Kind: delivery.NotAttempted, Reason: "composer_busy", Retry: true}
	if _, err := e.o.SendQueuedTurnNow(bg(), "qb", "r"); err == nil {
		t.Fatal("refused")
	}
	eq(t, e.userQueue(t), "A,C")
	eq(t, e.row(t, "qb"), "failed/unknown/"+sameTime)
	eq(t, scalarString(t, e.store, "SELECT content FROM messages WHERE id='mb'"), "B")
}

func TestADaemonThatDiesDuringASteeredSendNowNeitherLosesNorRepeatsTheMessage(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, original, note string
		arm                  func(*steerEnv)
	}{
		{"typing", "failed/unknown/" + sameTime, stop.ReplacedUnknownNote, func(e *steerEnv) { e.s.d.ClaudeSteer = crashingSteer{} }},
		{"before the message is saved", "failed/unknown/" + sameTime, stop.ReplacedUnknownNote, func(e *steerEnv) { e.s.d.Supplements = crashingSupplement{e.sf} }},
		{"before the original is closed", "failed/failed/" + sameTime, queuedSendNowNote, func(e *steerEnv) { e.o.d.Owed = crashingOwed{storeFakes: e.orchEnv.sf} }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e, svc := newReplacingSteer(t)
			tc.arm(e)
			crashing(t, func() { _, _ = e.o.SendQueuedTurnNow(bg(), "qb", "r") })
			eq(t, svc.AdoptUnboundSendNows(bg(), db.Now()), true)
			eq(t, e.row(t, "qb"), tc.original)
			notes := scalarString(t, e.store, "SELECT group_concat(content, '|') FROM messages WHERE turn_id='qb' AND role='system'")
			eq(t, strings.HasSuffix(notes, tc.note), true, notes)
			eq(t, e.userQueue(t), "A,C")
			eq(t, scalarString(t, e.store, "SELECT content FROM messages WHERE id='mb'"), "B")
			e.running(t)
		})
	}
}

type crashingSteer struct{}

func (crashingSteer) SteerDelivery(context.Context, ports.BotLockGuard, queue.RunClient, db.Run, db.Bot, string, queue.Plan) (queue.Delivered, error) {
	panic(crash{})
}

func TestASteerWhoseMessageCouldNotBeSavedSaysItDoesNotKnow(t *testing.T) {
	t.Parallel()
	e, _ := newReplacingSteer(t)
	e.sf.insertErr = errors.New("disk I/O error")
	if _, err := e.o.SendQueuedTurnNow(bg(), "qb", "r"); lcKind(err) != ports.LcUncommitted {
		t.Fatal(err)
	}
	eq(t, e.row(t, "qb"), "failed/unknown/"+sameTime)
	eq(t, e.userQueue(t), "A,C")
}

func TestRelayAndDaemonMessagesWaitBehindAUserMessageThatRetriesLater(t *testing.T) {
	t.Parallel()
	from := "other"
	for name, send := range map[string]func(e *orchEnv, crid string) (ports.PromptOut, error){
		"relay": func(e *orchEnv, crid string) (ports.PromptOut, error) {
			return e.o.PromptFromAPIQueueIfBusy(bg(), "b", "relay", crid, nil, TrustedRelay(&from), false, nil)
		},
		"daemon": func(e *orchEnv, crid string) (ports.PromptOut, error) {
			return e.o.PromptFromAPIQueueIfBusy(bg(), "b", "relay", crid, nil, DaemonNoticeRelay(&from), false, nil)
		},
		"dispatch": func(e *orchEnv, crid string) (ports.PromptOut, error) {
			return e.o.PromptRelayedQueueable(bg(), "b", "relay", crid, &from, ports.QueueClassRelay)
		},
	} {
		t.Run(name, func(t *testing.T) {
			e := newOrchEnv(t, "claude", queuedUserSeed, "INSERT INTO bots (id, project_id, name, kind, hook_token, created_at) VALUES ('other','p','other','claude','h-other','t');",
				"UPDATE turns SET next_flush_at='2999-01-01T00:00:00.000Z' WHERE id='q';")
			withRealBusy(t, e)
			e.client.setScreen("❯ \n")
			out, err := send(e, "one")
			if err != nil {
				t.Fatal(err)
			}
			eq(t, out.Delivery, "queued")
			eq(t, strings.Join(e.f.flushes, ","), "queued")
			e.noDelivery(t)
			head, err := queuedHead(e)
			if err != nil {
				t.Fatal(err)
			}
			eq(t, head, "q", "使用者 lane 先送")
			_, err = send(e, "two")
			eq(t, lcKind(err), ports.LcConflict, "自己那條 lane 還是只有一則")
			eq(t, e.userQueue(t), "排著的那一句")

			exec(t, e.store, "UPDATE turns SET status='failed' WHERE status='queued'")
			if out, err = send(e, "three"); err != nil {
				t.Fatal(err)
			}
			eq(t, out.Delivery, "ok", "沒有人排著就照舊直接送")
		})
	}
}

func queuedHead(e *orchEnv) (id string, err error) {
	err = e.store.Read(func(q db.CoreConn) error {
		turn, err := db.QueuedTurnForBot(bg(), q, "b")
		if turn != nil {
			id = turn.ID
		}
		return err
	})
	return id, err
}

func neverKept(context.Context, ports.BotID) (string, bool) { return "", false }
