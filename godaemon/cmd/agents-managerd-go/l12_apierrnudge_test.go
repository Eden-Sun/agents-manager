package main

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/apierrnudge"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/hookrecv"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/prompt"
)

const l12Cut = "⏺ API Error: Connection lost mid-response. Please try again."

func l12CutShort(t *testing.T) *l12World {
	t.Helper()
	w := l12Core(t, `INSERT INTO turns (id, conversation_id, run_id, origin, status, delivery, prompt_text, created_at) VALUES ('cut','c','r','web','in_flight','ok','do it','2026-12-12T00:00:01.000Z');
INSERT INTO messages (id, conversation_id, turn_id, role, content, source, created_at) VALUES ('m','c','cut','user','do it','web','2026-12-12T00:00:01.000Z');`)
	l12Transcript(t, w)
	w.pane.edit(func(p *l12Pane) { p.transcript, p.tail = []string{"do it"}, l12Cut })
	return w
}

func l12StopFailure(t *testing.T, w *l12World) {
	t.Helper()
	rt, err := w.lcObs.hooks.runtime()
	if err != nil {
		t.Fatal(err)
	}
	run := "r"
	if err := rt.processor.Process(context.Background(), hookrecv.HookBody{BotID: "b", Provider: "claude", RunID: &run, Payload: map[string]any{
		"hook_event_name": "StopFailure", "session_id": "sess", "error": "server_error",
	}}); err != nil {
		t.Fatal(err)
	}
}

func l12Armed(t *testing.T, w *l12World) {
	t.Helper()
	l12StopFailure(t, w)
	l12Until(t, "the capture after the StopFailure waits for the screen", func() bool { return w.clock.count(time.Second) == 1 })
	w.clock.pass(time.Second)
	l12Until(t, "the nudge is armed", func() bool { return w.clock.count(apierrnudge.Wait) == 1 })
}

func l12Nudges(t *testing.T, w *l12World) []string {
	t.Helper()
	return l12Rows(t, w.core, "SELECT client_request_id||' '||status FROM turns WHERE client_request_id LIKE 'api-error-nudge:%' ORDER BY rowid")
}

func l12PassJudged(t *testing.T, w *l12World, d time.Duration) {
	t.Helper()
	_, before := w.locks.counts()
	w.clock.pass(d)
	l12Until(t, "the wait is judged under the bot lock", func() bool { _, n := w.locks.counts(); return n > before })
}

func TestATurnCutShortByTheAPIGetsOneContinuePromptInThePane(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("transcript reading (OpenRegular) is unsupported_on_windows and not yet ported")
	}
	w := l12CutShort(t)
	l12Armed(t, w)
	if err := w.lcErr.nudges.CaptureAfterFallback(context.Background(), "b", "r"); err != nil {
		t.Fatal(err)
	}
	w.clock.pass(apierrnudge.Wait - 2*time.Second)
	if got := l12Nudges(t, w); len(got) != 0 {
		t.Fatalf("nudged before the wait was over: %q", got)
	}
	w.clock.hurry()
	w.pane.edit(func(p *l12Pane) { p.onTyped = func() { p.edit(func(p *l12Pane) { p.tail = "" }) } })
	w.clock.pass(2 * time.Second)
	l12Until(t, "the continue prompt is submitted", func() bool { return len(w.pane.got()) == 1 })
	if got := w.pane.got()[0]; !strings.Contains(got, "上一輪回應被 API 斷線截斷") || !strings.Contains(got, "Connection lost") {
		t.Fatal(got)
	}
	l12Until(t, "the continue turn is in flight", func() bool { return slices.Equal(l12Nudges(t, w), []string{"api-error-nudge:cut in_flight"}) })

	l12Exec(t, w.core, "UPDATE runs SET agent_status='idle' WHERE id='r'")
	w.pane.edit(func(p *l12Pane) { p.onTyped, p.tail = nil, "⏺ API Error: Connection lost again. Please try again." })
	l12StopFailure(t, w)
	l12Until(t, "the second error is captured", func() bool {
		return l12Rows(t, w.core, "SELECT COALESCE(turn_error,'') LIKE '%Connection lost again%' FROM runs WHERE id='r'")[0] == "1"
	})
	l12Until(t, "no continue wait is left", func() bool { return !slices.Contains(w.state.Background.Unfinished(), "api-error-nudge") })
	if got := w.clock.count(apierrnudge.Wait); got != 1 {
		t.Fatalf("a continue prompt that was cut short armed another one: %d waits", got)
	}
	l12Want(t, "continue turns", l12Nudges(t, w), "api-error-nudge:cut failed")
	if got := w.pane.got(); len(got) != 1 {
		t.Fatalf("typed again: %q", got)
	}
}

func TestNothingIsTypedWhenTheWorkMovedOnDuringTheWait(t *testing.T) {
	for name, meanwhile := range map[string]func(t *testing.T, w *l12World){
		"the user interrupted": func(_ *testing.T, w *l12World) {
			w.lcRun.stop.NoteUserInterruptOf(context.Background(), db.Bot{ID: "b", Kind: "claude"}, db.Run{ID: "r", BotID: "b"}, nil)
		},
		"a prompt is already queued": func(t *testing.T, w *l12World) {
			l12Exec(t, w.core, "INSERT INTO turns (id, conversation_id, origin, status, delivery, client_request_id, prompt_text, created_at) VALUES ('q','c','web','queued','pending','q','mine',?)", db.Now())
		},
		"a newer turn came and went": func(t *testing.T, w *l12World) {
			l12Exec(t, w.core, "INSERT INTO turns (id, conversation_id, run_id, origin, status, delivery, created_at, completed_at) VALUES ('n','c','r','web','completed','ok',?,?)", db.Now(), db.Now())
		},
		"the run was replaced": func(t *testing.T, w *l12World) {
			l12Exec(t, w.core, "UPDATE runs SET state='exited', ended_at=? WHERE id='r'", db.Now())
			l12Exec(t, w.core, "INSERT INTO runs (id, bot_id, state, agent_status, pane_id, agent_name, herdr_session, pane_typed, started_at, turn_error) SELECT 'r2', bot_id, 'running', 'idle', pane_id, agent_name, herdr_session, 1, ?, turn_error FROM runs WHERE id='r'", db.Now())
		},
		"the bot is working again": func(t *testing.T, w *l12World) {
			l12Exec(t, w.core, "UPDATE runs SET agent_status='working' WHERE id='r'")
		},
	} {
		t.Run(name, func(t *testing.T) {
			w := l12CutShort(t)
			l12Armed(t, w)
			meanwhile(t, w)
			l12PassJudged(t, w, apierrnudge.Wait)
			l12Want(t, "continue turns", l12Nudges(t, w))
			if got := w.pane.got(); len(got) != 0 {
				t.Fatalf("typed: %q", got)
			}
		})
	}
}

func TestAWaitCutOffByAShutdownIsGivenUpAndNotPickedUpByTheNextDaemon(t *testing.T) {
	w := l12CutShort(t)
	l12Armed(t, w)
	l12Stop(t, w)
	w.clock.pass(apierrnudge.Wait)
	l12Want(t, "continue turns", l12Nudges(t, w))

	next := l12Restart(t, w)
	next.pane.edit(func(p *l12Pane) { p.tail = l12Cut })
	if _, err := next.lcSend.send.Queue.RearmRetries(context.Background()); err != nil {
		t.Fatal(err)
	}
	next.clock.pass(apierrnudge.Wait)
	l12Want(t, "continue turns after the restart", l12Nudges(t, next))
	if got := append(w.pane.got(), next.pane.got()...); len(got) != 0 {
		t.Fatalf("typed: %q", got)
	}
}

const l12MidTool = `{"type":"user","message":{"role":"user","content":"do it"}}
{"type":"assistant","message":{"role":"assistant","content":[{"type":"tool_use","id":"t","name":"Bash","input":{}}]}}
`

func l12Resumed(t *testing.T) *l12World {
	t.Helper()
	w := l12Core(t, "")
	l12Transcript(t, w)
	config := filepath.Join(w.shadowRoot, "claude")
	path := filepath.Join(config, "projects", "-p", "sess.jsonl")
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(l12MidTool), 0o600); err != nil {
		t.Fatal(err)
	}
	w.lcSend.peers.IdentityConfigDir = func(context.Context, string, *string) (string, error) { return config, nil }
	w.lcSend.peers.LocalTranscriptAllowed = func(_ context.Context, _ db.Bot, got string) bool { return got == path }
	w.pane.edit(func(p *l12Pane) { p.log = path })
	l12Exec(t, w.core, "UPDATE runs SET resume_outcome='verified', transcript_path=? WHERE id='r'", path)
	w.lcSend.send.Nudger.Arm(context.Background(), db.Bot{ID: "b", Kind: "claude"}, "r", "working")
	l12Until(t, "the ten idle seconds start", func() bool { return w.clock.count(prompt.NudgeIdleWait) == 1 })
	return w
}

func l12ResumeTurns(t *testing.T, w *l12World) []string {
	t.Helper()
	return l12Rows(t, w.core, "SELECT client_request_id||' '||status FROM turns ORDER BY rowid")
}

func TestARestartThatKilledAToolGetsOneContinuePromptHoweverOftenItIsPoked(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("transcript reading (OpenRegular) is unsupported_on_windows and not yet ported")
	}
	w := l12Resumed(t)
	for range 3 {
		w.lcObs.peers.nudges.Poke("b")
	}
	l12Until(t, "the pokes are judged", func() bool {
		return len(slices.DeleteFunc(w.state.Background.Unfinished(), func(n string) bool { return n != "resume-nudge" })) == 1
	})
	l12Want(t, "turns before the ten seconds are over", l12ResumeTurns(t, w))
	w.clock.pass(prompt.NudgeIdleWait)
	l12Until(t, "the continue prompt is submitted", func() bool { return len(w.pane.got()) == 1 })
	l12Want(t, "turns", l12ResumeTurns(t, w), "resume-nudge:r in_flight")
	w.lcObs.peers.nudges.Poke("b")
	w.clock.pass(prompt.NudgeIdleWait)
	l12Want(t, "sent", w.pane.got(), prompt.NudgeText)
}

func TestAResumedBotThatMovedOnIsNotToldToContinue(t *testing.T) {
	for name, meanwhile := range map[string]func(t *testing.T, w *l12World) []string{
		"the user interrupted": func(_ *testing.T, w *l12World) []string {
			w.lcRun.stop.NoteUserInterruptOf(context.Background(), db.Bot{ID: "b", Kind: "claude"}, db.Run{ID: "r", BotID: "b"}, nil)
			return nil
		},
		"a prompt is already queued": func(t *testing.T, w *l12World) []string {
			l12Exec(t, w.core, "INSERT INTO turns (id, conversation_id, origin, status, delivery, client_request_id, prompt_text, created_at) VALUES ('q','c','web','queued','pending','q','mine',?)", db.Now())
			return []string{"q queued"}
		},
		"the run ended": func(t *testing.T, w *l12World) []string {
			l12Exec(t, w.core, "UPDATE runs SET state='exited', ended_at=? WHERE id='r'", db.Now())
			return nil
		},
	} {
		t.Run(name, func(t *testing.T) {
			w := l12Resumed(t)
			want := meanwhile(t, w)
			l12PassJudged(t, w, prompt.NudgeIdleWait)
			l12Want(t, "turns", l12ResumeTurns(t, w), want...)
			l12Want(t, "sent", w.pane.got())
			if run, armed := w.lcSend.send.Nudger.ArmedRun("b"); armed {
				t.Fatalf("still armed for %s", run)
			}
		})
	}
}

func TestAResumeWaitCutOffByAShutdownIsNotPickedUpByTheNextDaemon(t *testing.T) {
	w := l12Resumed(t)
	l12Stop(t, w)
	w.clock.pass(prompt.NudgeIdleWait)
	l12Want(t, "turns", l12ResumeTurns(t, w))
	next := l12Restart(t, w)
	next.lcObs.peers.nudges.Poke("b")
	if got := next.clock.count(prompt.NudgeIdleWait); got != 0 {
		t.Fatalf("the next daemon waits again: %d", got)
	}
	l12Want(t, "turns after the restart", l12ResumeTurns(t, next))
	l12Want(t, "sent", append(w.pane.got(), next.pane.got()...))
}
