package hookproc

import (
	"slices"
	"testing"
	"time"
)

func (e env) submitAt(received, event string) {
	e.t.Helper()
	b := submitBody(e.t, "終端打的一句", "p1")
	if received != "" {
		b.ReceivedAt = &received
	}
	var id *string
	if event != "" {
		id = &event
	}
	if err := e.p.ProcessFor(ctx, b, id); err != nil {
		e.t.Fatal(err)
	}
}

func (e env) sendAt(bot, provider, payload, received string) {
	e.t.Helper()
	b := body(e.t, bot, provider, payload)
	b.ReceivedAt = &received
	if err := e.p.Process(ctx, b); err != nil {
		e.t.Fatal(err)
	}
}

func (e env) event(id, bot, bodyJSON, received string) {
	e.t.Helper()
	e.sql("INSERT INTO hook_events (id, bot_id, provider, source, body_json, received_at) VALUES (?,?,'claude','http',?,?)", id, bot, bodyJSON, received)
}

func TestAnAgyFailedStopForAnEarlierTurnLeavesTheCurrentOneAlone(t *testing.T) {
	t.Parallel()
	e := setup(t)
	e.fallback("old", "rg", "cg", "web", "第一件事")
	e.turn("t1", "rg", "cg", "web", "完全不同的第二件事")
	e.send("g", "agy", `{"hookEventName":"Stop","error":"boom","lastUserMessage":"第一件事"}`)
	if e.status("t1") != "in_flight" {
		t.Fatal(e.status("t1"))
	}
}

func TestAReplayedSubmitEventOpensNoSecondTurnAfterItsTurnClosed(t *testing.T) {
	t.Parallel()
	e := setup(t)
	e.submitAt("", "ev1")
	e.sql("UPDATE turns SET status='completed', completed_at=?", e.ago(0))
	e.submitAt("", "ev1")
	if e.turns() != "1" {
		t.Fatal(e.turns())
	}
}

func TestASubmitThatPredatesTheExternalTurnIsNotAttachedToIt(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		received, later, want string
	}{
		"just before the turn": {"2026-09-15T23:59:55.000Z", "", "終端打的一句"},
		"too long before":      {"2026-09-15T23:59:49.000Z", "", ""},
		"a Stop came after it": {"2026-09-15T23:59:55.000Z", "2026-09-15T23:59:58.000Z", ""},
	} {
		e := setup(t)
		e.turn("t1", "rc", "cc", "external", "")
		if c.later != "" {
			e.event("h1", "c", `{"run_id":"rc","payload":{"hook_event_name":"Stop"}}`, c.later)
		}
		e.submitAt(c.received, "")
		if got := e.users("t1"); got != c.want {
			t.Fatal(name, got)
		}
	}
}

func TestAFullyIdleStopOlderThanTheBackgroundEvidenceDoesNotEndTheTurn(t *testing.T) {
	t.Parallel()
	e := setup(t)
	e.turn("t1", "rg", "cg", "web", "做事")
	e.sendAt("g", "agy", `{"hookEventName":"Stop","fullyIdle":false,"lastUserMessage":"做事","lastAssistantMessage":"還在跑"}`, e.ago(time.Second))
	e.sendAt("g", "agy", `{"hookEventName":"Stop","fullyIdle":true,"lastUserMessage":"做事","lastAssistantMessage":"早先的"}`, e.ago(time.Minute))
	if e.status("t1") != "in_flight" {
		t.Fatal(e.status("t1"))
	}
}

func TestALateStopSkipsAFallbackTurnOpenedByAnotherPromptID(t *testing.T) {
	t.Parallel()
	e := setup(t)
	e.fallback("mine", "rc", "cc", "web", "第一件")
	e.fallback("other", "rc", "cc", "web", "第二件")
	e.event("h1", "c", `{"payload":{"prompt_id":"p-other"}}`, e.ago(time.Minute))
	e.sql("UPDATE turns SET claude_submit_event_id='h1' WHERE id='other'")
	e.send("c", "claude", claudeStop)
	if e.replies("mine") != "做完了" || e.replies("other") != "" {
		t.Fatal(e.replies("mine"), e.replies("other"))
	}
}

func TestAPendingInterruptionIsSettledBeforeTheTurnIsClosed(t *testing.T) {
	t.Parallel()
	e := setup(t)
	e.turn("t1", "rc", "cc", "web", "x")
	e.send("c", "claude", claudeStop)
	log := e.log.all()
	settled, closed := slices.Index(log, "settle false"), slices.Index(log, "turn t1")
	if settled < 0 || closed < 0 || settled > closed {
		t.Fatal(log)
	}
}

func TestAPromptTypedBeforeThePreviousAnswerIsNotStoredAgain(t *testing.T) {
	t.Parallel()
	for typedAgo, want := range map[time.Duration]string{time.Hour: "", 0: "再跑一次"} {
		e := setup(t)
		e.sql(`INSERT INTO turns (id, conversation_id, run_id, origin, status, created_at, completed_at)
VALUES ('done','cc','rc','web','completed',?,?)`, e.ago(2*time.Hour), e.ago(time.Minute))
		e.say("m", "cc", "done", "user", "再跑一次", "web")
		e.turn("t1", "rc", "cc", "external", "")
		e.send("c", "claude", `{"hook_event_name":"Stop","last_assistant_message":"好","agm_origin_kind":"human","agm_user_text":"再跑一次","agm_origin_at":"`+e.ago(typedAgo)+`"}`)
		if got := e.users("t1"); got != want {
			t.Fatal(typedAgo, got)
		}
	}
}

func TestANativeTurnIDOwnedByAnotherBotIsNotWrittenAndTheTurnStillCloses(t *testing.T) {
	t.Parallel()
	e := setup(t)
	e.sql(`INSERT INTO turns (id, conversation_id, run_id, origin, status, native_session_id, native_turn_id, created_at)
VALUES ('theirs','co','ro','web','completed','s1','p1','t')`)
	e.turn("t1", "rc", "cc", "web", "x")
	e.send("c", "claude", claudeStop)
	if got := e.one("SELECT status || '|' || native_session_id || '|' || COALESCE(native_turn_id,'') FROM turns WHERE id='t1'"); got != "completed|s1|" {
		t.Fatal(got)
	}
}
