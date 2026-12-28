package hookproc

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"
)

type wake struct {
	env
	path string
}

func newWake(t *testing.T) wake {
	e := setup(t)
	e.host.dir = t.TempDir()
	e.sql("UPDATE runs SET agent_status='idle' WHERE id='rc'")
	return wake{e, filepath.Join(e.host.dir, "t.jsonl")}
}

func (w wake) row() {
	w.t.Helper()
	line, err := json.Marshal(map[string]any{
		"type": "user", "uuid": "w1", "promptId": "p-wake", "isMeta": true, "turnOrigin": "scheduled", "wakeupSource": "schedule_wakeup",
		"scheduledTaskId": "961e", "timestamp": time.Now().UTC().Format(millisLayout),
		"message": map[string]any{"role": "user", "content": "check the build"},
	})
	if err == nil {
		err = os.WriteFile(w.path, append(line, '\n'), 0o600)
	}
	if err != nil {
		w.t.Fatal(err)
	}
}

func (w wake) hook(event, id string, fields map[string]any) {
	w.t.Helper()
	fields["hook_event_name"], fields["session_id"], fields["prompt_id"], fields["transcript_path"] = event, "sess-1", "p-wake", w.path
	payload, err := json.Marshal(fields)
	if err != nil {
		w.t.Fatal(err)
	}
	w.deliver(id, string(payload), w.real(0))
}

func (w wake) deliver(id, payload, received string) {
	w.t.Helper()
	if w.one("SELECT COUNT(*) FROM hook_events WHERE id=?", id) == "0" {
		w.event(id, "c", `{"payload":`+payload+`}`, received)
	}
	w.processEvent(id, payload, w.one("SELECT received_at FROM hook_events WHERE id=?", id))
}

func (w wake) submit(id string) {
	w.t.Helper()
	w.hook("UserPromptSubmit", id, map[string]any{"prompt": "check the build"})
}

func (w wake) shown() string {
	return w.one("SELECT COALESCE(group_concat(role, ','), '') FROM (SELECT role FROM messages ORDER BY rowid)")
}

func TestAScheduledWakeupIsAWorkingTurnWithANoteInsteadOfABubble(t *testing.T) {
	t.Parallel()
	w := newWake(t)
	w.row()
	w.submit("ev-1")
	sent := w.real(0)
	turn := w.inFlightIn("rc")
	if turn == "" || w.shown() != "system" {
		t.Fatal(turn, w.shown())
	}
	w.submit("ev-1")
	w.submit("ev-2")
	if w.turnsInRun("rc") != "1" || w.shown() != "system" {
		t.Fatal("a second delivery must add nothing", w.turnsInRun("rc"), w.shown())
	}
	w.hook("Stop", "ev-3", map[string]any{"stop_hook_active": false, "last_assistant_message": "green"})
	if w.turnsInRun("rc") != "1" || w.shown() != "system,assistant" || w.replies(turn) != "green" {
		t.Fatal(w.turnsInRun("rc"), w.shown(), w.replies(turn))
	}
	payload := w.one("SELECT json_extract(body_json, '$.payload') FROM hook_events WHERE id='ev-1'")
	w.deliver("ev-4", payload, sent)
	if w.turnsInRun("rc") != "1" || w.shown() != "system,assistant" {
		t.Fatal("a late delivery must add nothing", w.shown())
	}
}

func TestAWakeupRowWrittenAfterTheSubmitIsMarkedAtTheStop(t *testing.T) {
	t.Parallel()
	w := newWake(t)
	w.submit("ev-1")
	if w.inFlightIn("rc") == "" || w.shown() != "user" {
		t.Fatal(w.shown())
	}
	w.row()
	w.hook("Stop", "ev-2", map[string]any{"stop_hook_active": false, "last_assistant_message": "green"})
	if w.shown() != "system,assistant" || w.turnsInRun("rc") != "1" {
		t.Fatal(w.shown(), w.turnsInRun("rc"))
	}
}
