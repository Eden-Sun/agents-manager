package prompt

import (
	"strings"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/delivery"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/queue"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

const (
	claudeSendNowRun = `UPDATE runs SET status_json='{"version":"2.1.276 (Claude Code)","model_name":"Opus"}' WHERE id='r';`
	queuedUserSeed   = "INSERT INTO turns (id, conversation_id, origin, status, delivery, client_request_id, queue_class, created_at, prompt_text, awaits_idle) VALUES ('q','c','web','queued','pending','crid-q','user','2026-01-01T00:00:01.000Z','排著的那一句',1);" +
		"INSERT INTO messages (id, conversation_id, turn_id, role, content, source, created_at) VALUES ('mq','c','q','user','排著的那一句','web','2026-01-01T00:00:01.000Z');"
)

func (e *orchEnv) queuedStatus(t *testing.T) string {
	t.Helper()
	return scalarString(t, e.store, "SELECT status FROM turns WHERE id='q'")
}

func TestSendingAQueuedUserTurnNowWithdrawsItAndSendsItsTextOnce(t *testing.T) {
	t.Parallel()
	e := newOrchEnv(t, "claude", claudeSendNowRun, queuedUserSeed)
	e.client.setScreen("❯ \n")
	e.busy(t)
	e.f.sendNow = queue.SendNowOutcome{Kind: queue.SendNowInterrupted, Delivered: delivery.Delivered{Kind: delivery.Submitted}}
	out, err := e.o.SendQueuedTurnNow(bg(), "q", "r")
	if err != nil {
		t.Fatal(err)
	}
	eq(t, out.Delivery, "ok")
	eq(t, e.queuedStatus(t), "failed", "原排隊那則撤下，不會再被 flush 送一次")
	eq(t, scalarString(t, e.store, "SELECT content FROM messages WHERE turn_id='q' AND role='system'"), queuedSendNowNote)
	eq(t, scalarString(t, e.store, "SELECT content || '|' || IFNULL(sent_via,'-') FROM messages WHERE turn_id=? AND role='user'", out.TurnID), "排著的那一句|send_now")
	eq(t, e.f.called("sendnow|busy|"+out.TurnID), 1, e.f.calls)

	_, err = e.o.SendQueuedTurnNow(bg(), "q", "r")
	eq(t, conflictReason(t, err), turnNotQueued, "再按一次不重送")
	eq(t, e.f.called("sendnow"), 1, e.f.calls)
}

func TestAQueuedSendNowThatCannotTypeAnythingPutsTheTextBackInTheQueue(t *testing.T) {
	t.Parallel()
	e := newOrchEnv(t, "claude", claudeSendNowRun, queuedUserSeed)
	e.client.setScreen("❯ \n")
	e.busy(t)
	e.f.resumeWait = 3 * time.Second
	_, err := e.o.SendQueuedTurnNow(bg(), "q", "r")
	eq(t, conflictReason(t, err), sendNowFailed, err)
	body := lcBody(t, err)
	eq(t, body["requeued"], any(true), body)
	eq(t, body["detail"], any("resume_unverified"), body)
	eq(t, body["requeued_turn_id"], any("q"), body)
	eq(t, strings.Join(e.f.flushes, ","), "queued")
	eq(t, e.queuedStatus(t), "queued")
	eq(t, scalarString(t, e.store, "SELECT group_concat(role) FROM messages WHERE turn_id='q'"), "user", "沒有送出就不留說明")
	e.noDelivery(t)
}

func TestAQueuedSendNowLeavesTheQueueAloneWhenItCannotInterrupt(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, kind, expect, reason string
		seed                       string
	}{
		{"send-now unsupported", "codex", "r", "send_now_refused", ""},
		{"run changed", "claude", "old-run", "superseded_run", claudeSendNowRun},
		{"relay lane", "claude", "r", turnNotQueued, claudeSendNowRun + "UPDATE turns SET queue_class='relay' WHERE id='q'; UPDATE messages SET relay_from='other' WHERE id='mq';"},
		{"already claimed", "claude", "r", turnNotQueued, claudeSendNowRun + "UPDATE turns SET status='in_flight' WHERE id='q';"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newOrchEnv(t, tc.kind, queuedUserSeed, tc.seed)
			e.client.setScreen("❯ \n")
			e.busy(t)
			before := e.queuedStatus(t)
			_, err := e.o.SendQueuedTurnNow(bg(), "q", tc.expect)
			eq(t, conflictReason(t, err), tc.reason, err)
			eq(t, e.queuedStatus(t), before)
			eq(t, scalarInt(t, e.store, "SELECT COUNT(*) FROM messages WHERE turn_id='q' AND role='system'"), int64(0))
			eq(t, e.f.called("busy.queue"), 0, e.f.calls)
			e.noDelivery(t)
		})
	}
}

func TestSendingAnUnknownTurnNowIsNotFound(t *testing.T) {
	t.Parallel()
	e := newOrchEnv(t, "claude")
	_, err := e.o.SendQueuedTurnNow(bg(), "missing", "r")
	eq(t, lcKind(err), ports.LcNotFound, err)
}

func TestASteeringBotTakesTheQueuedTurnAsASteer(t *testing.T) {
	t.Parallel()
	e := newOrchEnv(t, "codex", queuedUserSeed, "UPDATE runs SET codex_instant_interrupt=1 WHERE id='r';")
	e.f.codexOn = true
	sf := &steerFakes{store: e.store}
	s, err := NewSteerer(SteerDeps{Store: e.store, Delivery: e.f, ClaudeSteer: sf, Draft: e.f, Supplements: sf, Attach: e.f, Prompts: e.o.d.Prompts})
	if err != nil {
		t.Fatal(err)
	}
	e.o.d.Steer = s
	e.busy(t)
	out, err := e.o.SendQueuedTurnNow(bg(), "q", "r")
	if err != nil {
		t.Fatal(err)
	}
	eq(t, out.TurnID+"|"+*out.SendNow, "busy|steered")
	eq(t, e.f.called("execute|"), 1, e.f.calls)
	eq(t, e.f.called("sendnow")+e.f.called("busy.queue"), 0, e.f.calls)
	eq(t, e.queuedStatus(t), "failed")
	eq(t, scalarString(t, e.store, "SELECT group_concat(content) FROM messages WHERE turn_id='q' AND role='system'"), queuedSendNowNote)
}
