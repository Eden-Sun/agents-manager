package hookproc

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
)

func (e env) storeEvent(payload, received string) string {
	e.t.Helper()
	id := db.NewULID()
	body := `{"payload":` + payload + `}`
	e.event(id, "c", body, received)
	return id
}

func (e env) promptPayload(hook, prompt, promptID string) string {
	e.t.Helper()
	payload, err := json.Marshal(map[string]any{"hook_event_name": hook, "session_id": "sess-1", "prompt_id": promptID, "prompt": prompt})
	if err != nil {
		e.t.Fatal(err)
	}
	return string(payload)
}

func (e env) processEvent(id, payload, received string) {
	e.t.Helper()
	b := body(e.t, "c", "claude", payload)
	b.ReceivedAt = &received
	if err := e.p.ProcessFor(ctx, b, &id); err != nil {
		e.t.Fatal(err)
	}
}

func (e env) promptAt(hook, prompt, promptID, received string) string {
	e.t.Helper()
	payload := e.promptPayload(hook, prompt, promptID)
	id := e.storeEvent(payload, received)
	e.processEvent(id, payload, received)
	return id
}

func (e env) replayPrompt(id, hook, prompt, promptID, received string) {
	e.t.Helper()
	e.processEvent(id, e.promptPayload(hook, prompt, promptID), received)
}

func (e env) submitPrompt(promptID, received string) {
	e.t.Helper()
	e.promptAt("UserPromptSubmit", "請跑測試", promptID, received)
}

func (e env) finishPrompt(hook, promptID, reply string) {
	e.t.Helper()
	payload, err := json.Marshal(map[string]any{"hook_event_name": hook, "session_id": "sess-1", "prompt_id": promptID, "stop_hook_active": false, "last_assistant_message": reply})
	if err != nil {
		e.t.Fatal(err)
	}
	now := e.real(0)
	id := e.storeEvent(string(payload), now)
	b := body(e.t, "c", "claude", string(payload))
	b.ReceivedAt = &now
	if err := e.p.ProcessFor(ctx, b, &id); err != nil {
		e.t.Fatal(err)
	}
}

func (e env) real(d time.Duration) string {
	return time.Now().Add(-d).UTC().Format(millisLayout)
}

func (e env) inFlightIn(run string) string {
	return e.one("SELECT COALESCE((SELECT id FROM turns WHERE run_id=? AND status='in_flight' ORDER BY created_at DESC LIMIT 1),'')", run)
}

func (e env) fallbackNow(turn string) {
	e.sql("UPDATE turns SET status='completed_fallback', completed_at=? WHERE id=?", e.real(0), turn)
}

func ptr(s string) *string { return &s }

func TestASubmitIsNotDroppedBecauseANeighbourWithAnotherPromptCompletedAfterItFired(t *testing.T) {
	t.Parallel()
	e := setup(t)
	e.submitPrompt("pa-1", e.real(3*time.Second))
	a := e.inFlightIn("rc")
	if a == "" {
		t.Fatal("A opens its turn")
	}
	e.finishPrompt("Stop", "pa-1", "A reply")
	if e.turnsInRun("rc") != "1" {
		t.Fatal(e.turnsInRun("rc"))
	}
	e.submitPrompt("pb-1", e.real(10*time.Second))
	b := e.inFlightIn("rc")
	if b == "" || e.users(b) != "請跑測試" || e.turnsInRun("rc") != "2" {
		t.Fatal("B's submit opens its own turn though A closed after it fired", b, e.users(b), e.turnsInRun("rc"))
	}
}

func TestASubmitWhosePromptAlreadyStoppedOpensNothingAndAReplayAddsNothing(t *testing.T) {
	t.Parallel()
	e := setup(t)
	e.promptAt("UserPromptSubmit", "請跑測試", "p-same", e.real(3*time.Second))
	e.finishPrompt("Stop", "p-same", "Done.")
	if e.turnsInRun("rc") != "1" {
		t.Fatal(e.turnsInRun("rc"))
	}
	late := e.promptAt("UserPromptSubmit", "請跑測試", "p-same", e.real(5*time.Second))
	e.replayPrompt(late, "UserPromptSubmit", "請跑測試", "p-same", e.real(5*time.Second))
	if e.turnsInRun("rc") != "1" || e.inFlightIn("rc") != "" {
		t.Fatal("a Stop that arrived first wins; the late submit opens no new turn", e.turnsInRun("rc"))
	}
}

func TestAFallbackNeighbourWithAnotherPromptNeitherDropsTheNextSubmitNorTakesItsReply(t *testing.T) {
	t.Parallel()
	e := setup(t)
	e.submitPrompt("pa-2", e.real(3*time.Second))
	a := e.inFlightIn("rc")
	e.fallbackNow(a)
	e.submitPrompt("pb-2", e.real(400*time.Millisecond))
	b := e.inFlightIn("rc")
	if b == "" {
		t.Fatal("B, sent before A closed, still opens its own turn")
	}
	e.finishPrompt("Stop", "pb-2", "B reply")
	if e.status(b) != "completed" || e.replies(b) != "B reply" {
		t.Fatal(e.status(b), e.replies(b))
	}
	if e.status(a) != "completed_fallback" || e.replies(a) != "" {
		t.Fatal("A's fallback is not claimed by B's Stop", e.status(a), e.replies(a))
	}
	if e.turnsInRun("rc") != "2" {
		t.Fatal(e.turnsInRun("rc"))
	}
}

func TestAStopForAPromptWithNoTurnNeverFillsAFallbackTurnOfAnotherPrompt(t *testing.T) {
	t.Parallel()
	e := setup(t)
	e.submitPrompt("pa-3", e.real(3*time.Second))
	a := e.inFlightIn("rc")
	e.fallbackNow(a)
	e.finishPrompt("Stop", "pb-3", "B reply")
	if e.status(a) != "completed_fallback" || e.replies(a) != "" {
		t.Fatal("another prompt's Stop does not overwrite the fallback turn", e.status(a), e.replies(a))
	}
	if e.turnsInRun("rc") != "2" {
		t.Fatal("it is recorded as an external turn", e.turnsInRun("rc"))
	}
}

func TestALateStopOfTheFallbackTurnStillFillsIt(t *testing.T) {
	t.Parallel()
	e := setup(t)
	e.submitPrompt("pa-4", e.real(3*time.Second))
	a := e.inFlightIn("rc")
	e.fallbackNow(a)
	e.finishPrompt("Stop", "pa-4", "A late reply")
	if e.status(a) != "completed" || e.replies(a) != "A late reply" || e.turnsInRun("rc") != "1" {
		t.Fatal(e.status(a), e.replies(a), e.turnsInRun("rc"))
	}
}

func TestAFallbackNeighbourWithAnotherPromptDoesNotFillAFailedSubmitEither(t *testing.T) {
	t.Parallel()
	e := setup(t)
	e.submitPrompt("pa-5", e.real(3*time.Second))
	a := e.inFlightIn("rc")
	e.fallbackNow(a)
	e.submitPrompt("pb-5", e.real(400*time.Millisecond))
	b := e.inFlightIn("rc")
	e.finishPrompt("StopFailure", "pb-5", "")
	if e.status(b) != "failed" {
		t.Fatal("B's failure closes B", e.status(b))
	}
	if e.replies(a) != "" || e.status(a) != "completed_fallback" {
		t.Fatal("A's fallback is not overwritten by B's failure", e.status(a), e.replies(a))
	}
}

func TestASubmitWithoutAPromptIDKeepsTheOldTimeRule(t *testing.T) {
	t.Parallel()
	e := setup(t)
	e.submitPrompt("pa-6", e.real(3*time.Second))
	a := e.inFlightIn("rc")
	e.finishPrompt("Stop", "pa-6", "A reply")
	b := body(t, "c", "claude", `{"hook_event_name":"UserPromptSubmit","session_id":"sess-1","prompt":"請跑測試"}`)
	at := e.real(10 * time.Second)
	b.ReceivedAt = &at
	if err := e.p.Process(ctx, b); err != nil {
		t.Fatal(err)
	}
	if e.turnsInRun("rc") != "1" || e.status(a) != "completed" {
		t.Fatal("a submit with no prompt id that is later than the Stop is dropped", e.turnsInRun("rc"))
	}
}

func TestAStopThatArrivesBeforeItsOwnSubmitIsNotOpenedTwice(t *testing.T) {
	t.Parallel()
	e := setup(t)
	e.submitPrompt("pa-7", e.real(3*time.Second))
	a := e.inFlightIn("rc")
	e.fallbackNow(a)
	fired := e.real(400 * time.Millisecond)
	e.finishPrompt("Stop", "pb-7", "B reply")
	if e.turnsInRun("rc") != "2" {
		t.Fatal("B's Stop arrived first and is recorded as an external turn", e.turnsInRun("rc"))
	}
	e.submitPrompt("pb-7", fired)
	if e.turnsInRun("rc") != "2" || e.inFlightIn("rc") != "" || e.replies(a) != "" {
		t.Fatal("the late submit of the same prompt opens nothing", e.turnsInRun("rc"))
	}
}

func TestAReplayedStopOfItsOwnSubmitAddsNothing(t *testing.T) {
	t.Parallel()
	e := setup(t)
	e.submitPrompt("pa-8", e.real(3*time.Second))
	a := e.inFlightIn("rc")
	e.fallbackNow(a)
	e.submitPrompt("pb-8", e.real(400*time.Millisecond))
	b := e.inFlightIn("rc")
	e.finishPrompt("Stop", "pb-8", "B reply")
	e.finishPrompt("Stop", "pb-8", "B reply")
	if e.replies(b) != "B reply" || e.turnsInRun("rc") != "2" || e.replies(a) != "" {
		t.Fatal("a replayed Stop writes no second reply", e.replies(b), e.turnsInRun("rc"))
	}
}

func TestAQueuedMessageReusingAClosedPromptIDOpensItsOwnTurn(t *testing.T) {
	t.Parallel()
	e := setup(t)
	e.submitPrompt("p1", e.real(3*time.Second))
	e.finishPrompt("Stop", "p1", "P1 reply")
	if e.turnsInRun("rc") != "1" {
		t.Fatal(e.turnsInRun("rc"))
	}
	e.submitPrompt("p1", e.real(-time.Second))
	fresh := e.inFlightIn("rc")
	if fresh == "" || e.users(fresh) != "請跑測試" || e.turnsInRun("rc") != "2" {
		t.Fatal("a queued message reusing a closed prompt id opens its own turn after the close", e.turnsInRun("rc"))
	}
}

func TestATaskNotificationSubmitWritesNoUserMessageAndOpensNoTurn(t *testing.T) {
	t.Parallel()
	e := setup(t)
	note := "<task-notification>\n<task-id>bq0k6ohty</task-id>\n<status>completed</status>\n</task-notification>"
	e.promptAt("UserPromptSubmit", note, "bg-1", e.real(3*time.Second))
	if e.turnsInRun("rc") != "0" || e.one("SELECT COUNT(*) FROM messages m JOIN turns t ON t.id=m.turn_id WHERE t.run_id='rc' AND m.role='user'") != "0" {
		t.Fatal("a background-job notification is not the user's words", e.turnsInRun("rc"))
	}
	e.submitPrompt("human-1", e.real(time.Second))
	turn := e.inFlightIn("rc")
	if turn == "" || e.users(turn) != "請跑測試" {
		t.Fatal("the human's own prompt still opens a turn", e.users(turn))
	}
}

func TestATaskNotificationSubmitDuringATurnLeavesThatTurnsPromptAlone(t *testing.T) {
	t.Parallel()
	e := setup(t)
	e.submitPrompt("pa-1", e.real(3*time.Second))
	turn := e.inFlightIn("rc")
	note := "<task-notification>\n<task-id>bq0k6ohty</task-id>\n</task-notification>"
	e.promptAt("UserPromptSubmit", note, "bg-2", e.real(time.Second))
	if e.inFlightIn("rc") != turn || e.users(turn) != "請跑測試" || e.turnsInRun("rc") != "1" {
		t.Fatal("a notification during a turn does not touch that turn's prompt", e.users(turn))
	}
}
