package prompt

import (
	"strings"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

func (e *orchEnv) userQueue(t *testing.T) string {
	t.Helper()
	return scalarString(t, e.store, "SELECT IFNULL(group_concat(prompt_text, ','),'') FROM (SELECT prompt_text FROM turns WHERE conversation_id='c' AND status='queued' AND queue_class='user' ORDER BY created_at, id)")
}

func (e *orchEnv) queueThree(t *testing.T) (ids []string) {
	t.Helper()
	for _, text := range []string{"A", "B", "C"} {
		out, err := e.o.PromptFromAPIQueueIfBusy(bg(), "b", text, "crid-"+text, nil, TrustedRelay(nil), false, nil)
		if err != nil {
			t.Fatal(err)
		}
		eq(t, out.Delivery, "queued")
		ids = append(ids, out.TurnID)
	}
	return ids
}

func TestTheSameRequestIdStillReturnsItsTurnWhenTheQueueIsFull(t *testing.T) {
	t.Parallel()
	e := newOrchEnv(t, "claude")
	withRealBusy(t, e)
	e.busy(t)
	ids := e.queueThree(t)
	_, err := e.o.PromptFromAPIQueueIfBusy(bg(), "b", "D", "crid-D", nil, TrustedRelay(nil), false, nil)
	body := slotTakenBody(t, err)
	eq(t, body["turn_id"], any(ids[0]))
	eq(t, body["limit"], any(int64(3)))
	again, err := e.o.PromptFromAPIQueueIfBusy(bg(), "b", "B", "crid-B", nil, TrustedRelay(nil), false, nil)
	if err != nil {
		t.Fatal(err)
	}
	eq(t, again.TurnID, ids[1])
	eq(t, e.userQueue(t), "A,B,C")
	e.noDelivery(t)
}

func TestAMessageSentWhileOthersStillWaitJoinsTheEndEvenWhenTheBotIsIdle(t *testing.T) {
	t.Parallel()
	e := newOrchEnv(t, "claude", queuedUserSeed)
	withRealBusy(t, e)
	e.client.setScreen("❯ \n")
	out, err := e.o.PromptFromAPIQueueIfBusy(bg(), "b", "後來的", "later", nil, TrustedRelay(nil), false, nil)
	if err != nil {
		t.Fatal(err)
	}
	eq(t, out.Delivery, "queued")
	eq(t, e.userQueue(t), "排著的那一句,後來的")
	eq(t, strings.Join(e.f.flushes, ","), "queued")
	e.noDelivery(t)
}

func TestSendNowOfTheMiddleOneLeavesTheOthersQueuedAndARefusalPutsItBackInTheMiddle(t *testing.T) {
	t.Parallel()
	e := newOrchEnv(t, "claude", claudeSendNowRun)
	withRealBusy(t, e)
	e.client.setScreen("❯ \n")
	e.busy(t)
	ids := e.queueThree(t)
	for i, at := range []string{"2026-01-01T00:00:01.000Z", "2026-01-01T00:00:02.000Z", "2026-01-01T00:00:03.000Z"} {
		exec(t, e.store, "UPDATE turns SET created_at=? WHERE id=?", at, ids[i])
	}
	e.f.resumeWait = 3 * time.Second
	_, err := e.o.SendQueuedTurnNow(bg(), ids[1], "r")
	body := lcBody(t, err)
	eq(t, body["requeued"], any(true), body)
	eq(t, e.userQueue(t), "A,B,C")
	requeued := ports.TurnID(body["requeued_turn_id"].(string))
	eq(t, requeued != ids[1], true)

	exec(t, e.store, "INSERT INTO turns (id, conversation_id, origin, status, delivery, queue_class, created_at, prompt_text, awaits_idle) VALUES ('extra','c','web','queued','pending','user','2026-01-01T00:00:04.000Z','D',1)")
	_, err = e.o.SendQueuedTurnNow(bg(), requeued, "r")
	eq(t, lcBody(t, err)["requeued"], any(true), err)
	eq(t, e.userQueue(t), "A,B,C,D", "放回不看上限")

	e.f.resumeWait = 0
	middle := scalarString(t, e.store, "SELECT id FROM turns WHERE status='queued' AND prompt_text='B'")
	if _, err := e.o.SendQueuedTurnNow(bg(), middle, "r"); err != nil {
		t.Fatal(err)
	}
	eq(t, e.userQueue(t), "A,C,D")
}
