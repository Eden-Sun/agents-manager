package main

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/hookrecv"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/observewire"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/poller"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/stop"
)

const l6Turn = `INSERT INTO turns (id, conversation_id, run_id, origin, status, delivery, prompt_text, created_at) VALUES ('t','c','r','web','in_flight','ok','do it','2026-12-12T00:00:01.000Z');
INSERT INTO messages (id, conversation_id, turn_id, role, content, source, created_at) VALUES ('m','c','t','user','do it','web','2026-12-12T00:00:01.000Z');`

const l6Deadline = 20 * time.Second

func l6Bounded(t *testing.T, w *l12World, what string, fn func(ctx context.Context) error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), l6Deadline)
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- fn(ctx) }()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("%s: %v", what, err)
		}
	case <-ctx.Done():
		t.Fatalf("%s is still waiting for the bot lock it already holds", what)
	}
	guard, err := w.state.BotLocks.LockBot(ctx, "b")
	if err != nil {
		t.Fatalf("%s kept the bot lock: %v", what, err)
	}
	guard.Unlock()
}

func l6Hook(t *testing.T, w *l12World, provider string, payload map[string]any) {
	t.Helper()
	rt, err := w.lcObs.hooks.runtime()
	if err != nil {
		t.Fatal(err)
	}
	run := "r"
	l6Bounded(t, w, payload["hook_event_name"].(string), func(ctx context.Context) error {
		return rt.processor.Process(ctx, hookrecv.HookBody{BotID: "b", Provider: provider, RunID: &run, Payload: payload})
	})
}

func l6Turns(t *testing.T, w *l12World) []string {
	t.Helper()
	return l12Rows(t, w.core, "SELECT id||' '||status||' '||delivery||' run='||COALESCE(run_id,'none') FROM turns ORDER BY rowid")
}

func TestAnInterruptHookClosesItsTurnUnderTheLockItHolds(t *testing.T) {
	w := l12Core(t, l6Turn)
	l6Hook(t, w, "claude", map[string]any{"hook_event_name": "UserPromptSubmit", "session_id": "sess", "prompt_id": "p", "prompt": "do it"})
	l6Hook(t, w, "claude", map[string]any{"hook_event_name": "Interrupt", "session_id": "sess", "prompt_id": "p", "source": "user"})
	l12Want(t, "turns", l6Turns(t, w), "t failed ok run=r")
	l12Want(t, "notes", l12Rows(t, w.core, "SELECT content FROM messages WHERE role='system'"), stop.InterruptNote)
	if _, held := w.lcRun.stop.HoldOf("b"); !held {
		t.Fatal("the interrupt was not noted")
	}
}

func TestAHookPaysBackAnInterruptTheDatabaseLostUnderTheLockItHolds(t *testing.T) {
	w := l12Core(t, l6Turn)
	l12DDL(t, w.core, "CREATE TRIGGER l6_block BEFORE UPDATE OF status ON turns BEGIN SELECT RAISE(ABORT,'l6 blocked'); END")
	if err := w.lcRun.stop.InterruptTurn(context.Background(), "b", nil); err == nil || !w.lcRun.stop.Owes("b", "t") {
		t.Fatalf("the close that could not be written is owed: %v", err)
	}
	l12DDL(t, w.core, "DROP TRIGGER l6_block")
	l6Hook(t, w, "claude", map[string]any{"hook_event_name": "StopFailure", "session_id": "sess", "error": "aborted"})
	l12Want(t, "turns", l6Turns(t, w), "t failed ok run=r")
	if w.lcRun.stop.Owes("b", "t") {
		t.Fatal("still owed")
	}
}

func TestAHookThatSettlesASendNowRecordsItsDeliveryUnderTheLockItHolds(t *testing.T) {
	w := l12Core(t, l6Turn+`INSERT INTO turns (id, conversation_id, origin, status, delivery, prompt_text, created_at) VALUES ('next','c','web','in_flight','pending','hurry','2026-12-12T00:00:02.000Z');`)
	l12DDL(t, w.core, "CREATE TRIGGER l6_block BEFORE UPDATE OF status ON turns BEGIN SELECT RAISE(ABORT,'l6 blocked'); END")
	if err := w.lcRun.stop.SendNowInterrupted(context.Background(), "b", "r", "t", "next"); err == nil {
		t.Fatal("the close was not blocked")
	}
	w.lcRun.stop.OweDelivery("b", "next", &stop.DeliveryRecord{Stored: "ok", Verified: true}, db.Now())
	l12DDL(t, w.core, "DROP TRIGGER l6_block")
	l6Hook(t, w, "claude", map[string]any{"hook_event_name": "StopFailure", "session_id": "sess", "error": "aborted"})
	l12Want(t, "turns", l6Turns(t, w), "t failed ok run=r", "next in_flight ok run=r")
}

type l6Home struct {
	observewire.Identities
	dir string
}

func (h l6Home) LocalHome() string { return h.dir }

func l6Asked(t *testing.T) *l12World {
	t.Helper()
	w := l12Core(t, l6Turn)
	w.lcObs.peers.mu.Lock()
	w.lcObs.peers.identities = l6Home{dir: w.shadowRoot}
	w.lcObs.peers.mu.Unlock()
	questions := []any{map[string]any{"question": "which one?", "header": "pick", "options": []any{}}}
	path := filepath.Join(w.shadowRoot, ".claude", "projects", "-p", "sess.jsonl")
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	var log []byte
	for _, line := range []map[string]any{
		{"type": "assistant", "message": map[string]any{"content": []any{map[string]any{"type": "tool_use", "id": "a1", "name": "AskUserQuestion", "input": map[string]any{"questions": questions}}}}},
		{"type": "user", "timestamp": "2026-12-12T00:00:05.000Z", "message": map[string]any{"content": []any{map[string]any{"type": "tool_result", "tool_use_id": "a1", "content": "answered"}}},
			"toolUseResult": map[string]any{"questions": questions, "answers": map[string]any{"which one?": "the left one"}, "annotations": map[string]any{}}},
	} {
		raw, err := json.Marshal(line)
		if err != nil {
			t.Fatal(err)
		}
		log = append(append(log, raw...), '\n')
	}
	if err := os.WriteFile(path, log, 0o600); err != nil {
		t.Fatal(err)
	}
	l12Exec(t, w.core, "UPDATE runs SET native_session_id='sess', transcript_path=? WHERE id='r'", path)
	return w
}

func l6Answers(t *testing.T, w *l12World) {
	t.Helper()
	got := l12Rows(t, w.core, "SELECT turn_id||' '||content FROM messages WHERE id LIKE 'ask:%'")
	if len(got) != 1 || !strings.HasPrefix(got[0], "t ") || !strings.Contains(got[0], "the left one") {
		t.Fatalf("want the answer once on the turn, got %q", got)
	}
}

func l6Fire(t *testing.T, w *l12World) {
	t.Helper()
	before := w.clock.count(poller.FallbackDelay)
	w.lcPoll.timers.Arm(context.Background(), "r", "b")
	l12Until(t, "the fallback timer runs", func() bool { return w.clock.count(poller.FallbackDelay) == before+1 })
	_, released := w.locks.counts()
	w.clock.pass(poller.FallbackDelay)
	l12Until(t, "the fallback gives its bot lock back", func() bool { _, n := w.locks.counts(); return n > released })
}

func TestAStopHookStoresTheAnswersUnderTheLockItHolds(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("transcript reading (OpenRegular) is unsupported_on_windows and not yet ported")
	}
	w := l6Asked(t)
	l6Hook(t, w, "claude", map[string]any{"hook_event_name": "Stop", "session_id": "sess", "prompt_id": "p", "last_assistant_message": "done"})
	l12Want(t, "turns", l6Turns(t, w), "t completed ok run=r")
	l6Answers(t, w)
}

func TestAFallbackTimerStoresTheAnswersUnderTheLockItHolds(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("transcript reading (OpenRegular) is unsupported_on_windows and not yet ported")
	}
	w := l6Asked(t)
	w.pane.edit(func(p *l12Pane) {
		p.fixed = map[string]string{"%1": "❯ do it\n⏺ all of it is done\n✻ Worked for 5s · done 1:07 AM\n──────\n❯\n"}
	})
	l6Fire(t, w)
	l12Want(t, "turns", l6Turns(t, w), "t completed_fallback ok run=r")
	l6Answers(t, w)
}

func TestAFallbackTimerCapturesAHooklessTurnUnderTheLockItHolds(t *testing.T) {
	w := l12Core(t, "")
	l12Exec(t, w.core, "UPDATE bots SET kind='codex', inject_hooks=0 WHERE id='b'")
	l12Exec(t, w.core, "UPDATE runs SET adopted=1 WHERE id='r'")
	w.pane.edit(func(p *l12Pane) { p.fixed = map[string]string{"%1": "› do it by hand\n• all of it is done\n› "} })
	l6Fire(t, w)
	l12Want(t, "messages", l12Rows(t, w.core, "SELECT m.role||' '||t.origin||' '||t.run_id||' '||m.content FROM messages m JOIN turns t ON t.id=m.turn_id ORDER BY m.rowid"),
		"user external r do it by hand", "assistant external r all of it is done")
}
