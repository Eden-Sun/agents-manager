package hookproc

import (
	"encoding/json"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/hookrecv"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

func claudeBody(t *testing.T, bot string, p map[string]any) hookrecv.HookBody {
	t.Helper()
	raw, err := json.Marshal(p)
	if err != nil {
		t.Fatal(err)
	}
	return body(t, bot, "claude", string(raw))
}

func (e env) claudeProcess(b hookrecv.HookBody) {
	e.t.Helper()
	if err := e.p.Process(ctx, b); err != nil {
		e.t.Fatal(err)
	}
}

func interruptPayload(prompt, source string, agent string) map[string]any {
	p := map[string]any{
		"hook_event_name": "Interrupt", "session_id": "sess-1", "prompt_id": prompt,
		"source": source, "via": "terminal", "reason": "stop", "permission_mode": "bypassPermissions",
	}
	if agent != "" {
		p["agent_id"] = agent
	}
	return p
}

func stopPayload(prompt, reply string) map[string]any {
	return map[string]any{"hook_event_name": "Stop", "session_id": "sess-1", "prompt_id": prompt, "stop_hook_active": false, "last_assistant_message": reply}
}

func submitPayload(prompt, promptID string) map[string]any {
	return map[string]any{"hook_event_name": "UserPromptSubmit", "session_id": "sess-1", "prompt_id": promptID, "prompt": prompt}
}

func (e env) liveClaudeTurn(id, createdAt string, remembered string) {
	e.t.Helper()
	e.sql("UPDATE runs SET native_session_id='sess-1' WHERE id='rc'")
	e.sql(`INSERT INTO turns (id, conversation_id, run_id, origin, status, delivery, prompt_text, created_at)
VALUES (?,'cc','rc','web','in_flight','ok','跑一次測試',?)`, id, createdAt)
	if remembered != "" {
		e.ints.prompts[ports.TurnID(id)] = remembered
	}
}

func (e env) interruptedLog(turn string, fromUser bool) bool {
	return e.log.has("interrupted " + turn + " " + map[bool]string{true: "true", false: "false"}[fromUser])
}

func (e env) interruptedAny() bool {
	for _, c := range e.log.all() {
		if strings.HasPrefix(c, "interrupted ") {
			return true
		}
	}
	return false
}

func TestAnInterruptClosesTheTurnThatOwnsItsPromptAndTakesTheUsersEsc(t *testing.T) {
	t.Parallel()
	e := setup(t)
	e.liveClaudeTurn("t1", e.ago(time.Minute), "p-1")
	e.claudeProcess(claudeBody(t, "c", interruptPayload("p-1", "user", "")))
	if !e.interruptedLog("t1", true) {
		t.Fatal("the user's Esc interrupts the turn that owns the prompt", e.log.all())
	}
}

func TestAnInterruptForAnotherPromptLeavesTheTurnAlone(t *testing.T) {
	t.Parallel()
	e := setup(t)
	e.liveClaudeTurn("t1", e.ago(time.Minute), "p-1")
	e.claudeProcess(claudeBody(t, "c", interruptPayload("p-2", "user", "")))
	if e.interruptedAny() || e.status("t1") != "in_flight" {
		t.Fatal("a prompt id that does not match changes nothing", e.log.all())
	}
}

func TestWithoutARememberedPromptAnInterruptChangesNothingEvenAfterTheTurnOpened(t *testing.T) {
	t.Parallel()
	e := setup(t)
	e.liveClaudeTurn("t1", e.ago(time.Minute), "")
	received := e.ago(-5 * time.Second)
	b := claudeBody(t, "c", interruptPayload("p-x", "user", ""))
	b.ReceivedAt = &received
	e.claudeProcess(b)
	if e.interruptedAny() || e.status("t1") != "in_flight" {
		t.Fatal("without a remembered prompt id nothing is guessed from time", e.log.all())
	}
}

func TestAnInterruptForTheOldTurnDoesNotCloseANewerTurnThatStartedBeforeItArrived(t *testing.T) {
	t.Parallel()
	e := setup(t)
	e.liveClaudeTurn("old", e.ago(time.Minute), "p-1")
	e.sql("UPDATE turns SET status='failed', completed_at=? WHERE id='old'", e.ago(0))
	e.sql(`INSERT INTO turns (id, conversation_id, run_id, origin, status, delivery, prompt_text, created_at)
VALUES ('newer','cc','rc','web','in_flight','ok','跑一次測試',?)`, e.ago(0))
	received := e.ago(-5 * time.Second)
	b := claudeBody(t, "c", interruptPayload("p-1", "user", ""))
	b.ReceivedAt = &received
	e.claudeProcess(b)
	if e.status("newer") != "in_flight" || e.interruptedAny() {
		t.Fatal("the newer turn is not closed by the old turn's Esc", e.log.all())
	}
}

func TestASubAgentInterruptIsIgnored(t *testing.T) {
	t.Parallel()
	e := setup(t)
	e.liveClaudeTurn("t1", e.ago(time.Minute), "p-1")
	e.claudeProcess(claudeBody(t, "c", interruptPayload("p-1", "user", "agent-7")))
	if e.status("t1") != "in_flight" || e.interruptedAny() {
		t.Fatal("a sub-agent's interrupt does not close the main turn", e.log.all())
	}
}

func TestALateInterruptAfterTheTurnClosedChangesNothing(t *testing.T) {
	t.Parallel()
	e := setup(t)
	e.liveClaudeTurn("t1", e.ago(time.Minute), "p-1")
	e.sql("UPDATE turns SET status='completed' WHERE id='t1'")
	before := e.turns()
	e.claudeProcess(claudeBody(t, "c", interruptPayload("p-1", "user", "")))
	if e.status("t1") != "completed" || e.turns() != before || e.interruptedAny() {
		t.Fatal("a late Interrupt opens no new turn and closes nothing", e.log.all())
	}
}

func TestALateStopDoesNotRevertTheInterruptedTurnAndKeepsItsReply(t *testing.T) {
	t.Parallel()
	e := setup(t)
	e.liveClaudeTurn("t1", e.ago(time.Minute), "p-1")
	e.sql("UPDATE turns SET status='failed', completed_at=? WHERE id='t1'", e.ago(0))
	e.claudeProcess(claudeBody(t, "c", stopPayload("p-1", "Done.")))
	if e.status("t1") != "failed" {
		t.Fatal("a failed turn does not go back to completed", e.status("t1"))
	}
	if e.one("SELECT COUNT(*) FROM messages m JOIN turns t ON t.id = m.turn_id WHERE t.run_id='rc' AND m.role='assistant' AND m.content='Done.'") != "1" {
		t.Fatal("the Stop's reply text is kept", e.log.all())
	}
}

func TestANonUserInterruptClosesTheTurnWithoutGrace(t *testing.T) {
	t.Parallel()
	e := setup(t)
	e.liveClaudeTurn("t1", e.ago(time.Minute), "p-1")
	e.claudeProcess(claudeBody(t, "c", interruptPayload("p-1", "tool", "")))
	if !e.interruptedLog("t1", false) {
		t.Fatal("a non-user interrupt is recorded as not from the user", e.log.all())
	}
}

func TestATerminalPromptRemembersItsPromptIDSoTheInterruptFindsItsTurn(t *testing.T) {
	t.Parallel()
	e := setup(t)
	e.claudeProcess(claudeBody(t, "o", submitPayload("請跑測試", "p-9")))
	turn := e.one("SELECT id FROM turns WHERE run_id='ro' AND status='in_flight'")
	e.claudeProcess(claudeBody(t, "o", interruptPayload("p-9", "user", "")))
	if !e.interruptedLog(turn, true) {
		t.Fatal("the terminal's prompt id finds the turn the Esc interrupts", e.log.all())
	}
}

func TestATerminalSubmitThatFellBackTakesTheRealReplyWhenItsStopArrives(t *testing.T) {
	t.Parallel()
	e := setup(t)
	e.claudeProcess(claudeBody(t, "o", submitPayload("請跑測試", "p-5")))
	turn := e.one("SELECT id FROM turns WHERE run_id='ro' AND status='in_flight'")
	e.sql("UPDATE turns SET status='completed_fallback', completed_at=? WHERE id=?", e.ago(0), turn)
	e.claudeProcess(claudeBody(t, "o", stopPayload("p-5", "Done.")))
	if e.status(turn) != "completed" {
		t.Fatal("the real Stop completes the fallback turn", e.status(turn))
	}
	if e.turnsInRun("ro") != "1" {
		t.Fatal("there is still only one turn")
	}
	if e.one("SELECT COUNT(*) FROM messages WHERE turn_id=? AND role='assistant' AND content='Done.'", turn) != "1" {
		t.Fatal("the full reply is written once")
	}
}

func TestARepeatedSubmitOfAClosedPromptOpensItsTurnWithoutFailing(t *testing.T) {
	t.Parallel()
	e := setup(t)
	e.claudeProcess(claudeBody(t, "o", submitPayload("請跑測試", "p-7")))
	first := e.one("SELECT id FROM turns WHERE run_id='ro' AND status='in_flight'")
	e.sql("UPDATE turns SET status='completed', completed_at=? WHERE id=?", e.ago(0), first)
	e.claudeProcess(claudeBody(t, "o", submitPayload("請跑測試", "p-7")))
	second := e.one("SELECT id FROM turns WHERE run_id='ro' AND status='in_flight'")
	if second == first {
		t.Fatal("a second turn is opened for the repeated prompt", second)
	}
}

func TestARecordedClaude2_1_336EscClosesTheTurnItInterrupted(t *testing.T) {
	t.Parallel()
	raw, err := os.ReadFile(filepath.Join("testdata", "claude_2.1.336_interrupt_hooks.json"))
	if err != nil {
		t.Fatal(err)
	}
	var fixture struct {
		Cases []struct {
			Name   string           `json:"name"`
			Events []map[string]any `json:"events"`
		} `json:"cases"`
	}
	if err := json.Unmarshal(raw, &fixture); err != nil {
		t.Fatal(err)
	}
	var events []map[string]any
	for _, c := range fixture.Cases {
		if c.Name == "a_esc_mid_turn_after_skill_tool" {
			events = c.Events
		}
	}
	if events == nil {
		t.Fatal("the fixture case is present")
	}
	var submit, interrupt map[string]any
	for _, ev := range events {
		switch ev["hook"] {
		case "UserPromptSubmit":
			submit = ev["p"].(map[string]any)
		case "Interrupt":
			interrupt = ev["p"].(map[string]any)
		}
	}
	submitPayload := maps.Clone(submit)
	submitPayload["prompt"] = "請跑測試"
	e := setup(t)
	e.sql("UPDATE runs SET native_session_id=? WHERE id='ro'", submit["session_id"])
	e.claudeProcess(claudeBody(t, "o", submitPayload))
	turn := e.one("SELECT id FROM turns WHERE run_id='ro' AND status='in_flight'")
	e.claudeProcess(claudeBody(t, "o", interrupt))
	if !e.interruptedLog(turn, true) {
		t.Fatal("the real 2.1.336 Esc payload interrupts the turn it opened", e.log.all())
	}
}
