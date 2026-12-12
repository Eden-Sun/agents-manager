package prompt

import (
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

type gatedSend struct {
	name, line, unsupported, what string
	call                          func(*Slash, string) (LoginOut, error)
}

var gatedSends = []gatedSend{
	{"login", "/login", "login_unsupported", "in-session login command", func(s *Slash, bot string) (LoginOut, error) { return s.Login(testCtx, bot) }},
	{"low-priority", "/low-priority", "low_priority_unsupported", "/low-priority command", func(s *Slash, bot string) (LoginOut, error) { return s.LowPriority(testCtx, bot) }},
}

func TestLoginAndLowPriorityTypeUnderTheBotLockAfterMarkingThePane(t *testing.T) {
	t.Parallel()
	for _, g := range gatedSends {
		e := newSlashEnv(t, "claude", settledComposer)
		var heldAtEnter []bool
		e.client.onEnter = func(screen string) string {
			guard, ok := e.s.d.Locks.TryLockBot("b")
			if ok {
				guard.Unlock()
			}
			heldAtEnter = append(heldAtEnter, !ok)
			return screen
		}
		out, err := g.call(e.s, "b")
		eq(t, err, nil, g.name)
		eq(t, out, LoginOut{RunID: "r", Kind: "claude", Command: g.line}, g.name)
		eq(t, reflect.DeepEqual(e.client.texts, []string{g.line}), true, g.name, e.client.texts)
		eq(t, strings.Join(e.keys(), ","), "Enter", g.name)
		eq(t, reflect.DeepEqual(heldAtEnter, []bool{true}), true, g.name, "the bot lock must be held while typing")
		eq(t, reflect.DeepEqual(e.f.memo, []string{"r"}), true, g.name, e.f.memo)
		eq(t, scalarInt(t, e.store, "SELECT pane_typed FROM runs WHERE id='r'"), int64(1), g.name)
		guard, ok := e.s.d.Locks.TryLockBot("b")
		eq(t, ok, true, g.name, "the bot lock is released on return")
		guard.Unlock()
		eq(t, e.client.calls[0], "pane.send_text", g.name)
	}
}

func TestLoginAndLowPriorityRefuseWithRustsBodiesAndTypeNothing(t *testing.T) {
	t.Parallel()
	for _, g := range gatedSends {
		for _, c := range []struct {
			name, kind, seed string
			reason           string
			withRun          bool
		}{
			{name: "no run", kind: "claude", seed: "DELETE FROM runs", reason: "not_running"},
			{name: "run not running", kind: "claude", seed: "UPDATE runs SET state='starting'", reason: "not_running", withRun: true},
			{name: "agent working", kind: "claude", seed: "UPDATE runs SET agent_status='working'", reason: "agent_busy", withRun: true},
			{name: "agent blocked", kind: "claude", seed: "UPDATE runs SET agent_status='blocked'", reason: "agent_busy", withRun: true},
			{name: "turn in flight", kind: "claude", seed: "INSERT INTO turns (id, conversation_id, run_id, origin, status, delivery, prompt_text, created_at) VALUES ('t','c','r','web','in_flight','ok','x','t')", reason: "turn_in_flight", withRun: true},
			{name: "blank pane", kind: "claude", seed: "UPDATE runs SET pane_id='  '", reason: "no_pane", withRun: true},
			{name: "no pane", kind: "claude", seed: "UPDATE runs SET pane_id=NULL", reason: "no_pane", withRun: true},
		} {
			e := newSlashEnv(t, c.kind, settledComposer)
			exec(t, e.store, c.seed)
			_, err := g.call(e.s, "b")
			var lc *ports.LcError
			if !errors.As(err, &lc) || lc.Kind != ports.LcConflict {
				t.Fatalf("%s/%s: want 409, got %v", g.name, c.name, err)
			}
			want := map[string]any{"error": "conflict", "reason": c.reason, "bot_id": "b"}
			if c.withRun {
				want["run_id"] = "r"
			}
			eq(t, reflect.DeepEqual(lc.Body, want), true, g.name, c.name, lc.Body)
			eq(t, len(e.client.calls), 0, g.name, c.name)
			eq(t, e.runs.calls, 0, g.name, c.name)
			eq(t, len(e.f.memo), 0, g.name, c.name)
		}
	}
}

func TestLoginAndLowPriorityNameTheKindsWithoutTheCommand(t *testing.T) {
	t.Parallel()
	for _, g := range gatedSends {
		kinds := []string{"codex", "agy", "claude-api"}
		if g.name == "low-priority" {
			kinds = append(kinds, "grok")
		}
		for _, kind := range kinds {
			e := newSlashEnv(t, kind, settledComposer)
			_, err := g.call(e.s, "b")
			var lc *ports.LcError
			if !errors.As(err, &lc) || lc.Kind != ports.LcBadValue {
				t.Fatalf("%s/%s: want 400 bad value, got %v", g.name, kind, err)
			}
			want := map[string]any{"error": g.unsupported, "kind": kind, "message": kind + " has no " + g.what}
			eq(t, reflect.DeepEqual(lc.Body, want), true, g.name, kind, lc.Body)
			eq(t, len(e.client.calls), 0, g.name, kind)
		}
	}
	e := newSlashEnv(t, "grok", settledComposer)
	out, err := e.s.Login(testCtx, "b")
	eq(t, err == nil && out.Command == "/login" && out.Kind == "grok", true, err)
}

func TestLoginAndLowPriorityStopBeforeTypingWhenTheClientOrThePaneMarkFails(t *testing.T) {
	t.Parallel()
	for _, g := range gatedSends {
		e := newSlashEnv(t, "claude", settledComposer)
		_, err := g.call(e.s, "nobody")
		var lc *ports.LcError
		eq(t, errors.As(err, &lc) && lc.Kind == ports.LcNotFound && lc.Message == "bot", true, g.name, err)

		gone := &ports.LcError{Kind: ports.LcUnavailable, Message: "host gone"}
		e.runs.clientErr = gone
		_, err = g.call(e.s, "b")
		eq(t, err == error(gone), true, g.name, "the client error passes through as is", err)
		eq(t, len(e.f.memo), 0, g.name)
		eq(t, scalarInt(t, e.store, "SELECT pane_typed FROM runs WHERE id='r'"), int64(0), g.name)

		e = newSlashEnv(t, "claude", settledComposer, "CREATE TRIGGER no_mark BEFORE UPDATE OF pane_typed ON runs BEGIN SELECT RAISE(ABORT, 'disk full'); END;")
		_, err = g.call(e.s, "b")
		if !errors.As(err, &lc) || lc.Kind != ports.LcUpstream || !strings.HasPrefix(lc.Message, "pane_typed_not_persisted: ") {
			t.Fatalf("%s: a pane mark that does not persist is 502 pane_typed_not_persisted, got %v", g.name, err)
		}
		eq(t, len(e.client.calls), 0, g.name, "nothing may be typed into an unmarked pane")
	}
}
