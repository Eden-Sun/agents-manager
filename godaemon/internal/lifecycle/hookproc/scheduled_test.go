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
	if fields["prompt_id"] == nil {
		fields["prompt_id"] = "p-wake"
	}
	fields["hook_event_name"], fields["session_id"], fields["transcript_path"] = event, "sess-1", w.path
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

func TestWhatTheUserTypedInThePaneIsNeverRewritten(t *testing.T) {
	t.Parallel()
	for _, typed := range []string{"check", "check the build", "check the builds", "please check the build"} {
		for _, before := range []bool{true, false} {
			w := newWake(t)
			w.row()
			say := func() {
				now := w.real(0)
				payload, err := json.Marshal(map[string]any{"hook_event_name": "UserPromptSubmit", "session_id": "sess-1", "prompt_id": "p-typed", "transcript_path": w.path, "prompt": typed})
				if err != nil {
					t.Fatal(err)
				}
				w.deliver("ev-typed", string(payload), now)
				w.hook("Stop", "ev-typed-stop", map[string]any{"prompt_id": "p-typed", "stop_hook_active": false, "last_assistant_message": "typed reply"})
			}
			wake := func() {
				w.submit("ev-wake")
				w.hook("Stop", "ev-wake-stop", map[string]any{"stop_hook_active": false, "last_assistant_message": "wake reply"})
			}
			if before {
				say()
				wake()
			} else {
				wake()
				say()
			}
			got := w.one("SELECT COALESCE(group_concat(content, '|'), '') FROM (SELECT content FROM messages WHERE role='user' ORDER BY rowid)")
			notes := w.one("SELECT COUNT(*) FROM messages WHERE role='system' AND content LIKE '{\"type\":\"scheduled\"%'")
			if got != typed || notes != "1" {
				t.Fatal(typed, before, got, notes, w.shown())
			}
		}
	}
}
