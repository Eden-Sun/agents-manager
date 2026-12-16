package stop

import (
	"os"
	"slices"
	"testing"
)

func stuckEnv(t *testing.T, status string, screen *paneState) *env {
	t.Helper()
	e := newEnv(t)
	e.turn("t1", "completed")
	e.exec("UPDATE runs SET agent_status=?, agent_status_since='2026-09-16T11:00:00.000Z' WHERE id='r'", status)
	e.h.screens["p1"] = screen
	return e
}

func (e *env) runStatus() string { return e.str("SELECT agent_status FROM runs WHERE id='r'") }

func TestAbortSettlesStuckStatusWhenScreenProvesIdle(t *testing.T) {
	raw, err := os.ReadFile("testdata/abort-idle-screen.txt")
	if err != nil {
		t.Fatal(err)
	}
	for _, status := range []string{"blocked", "unknown", "working"} {
		e := stuckEnv(t, status, &paneState{raw: string(raw)})
		out, err := e.s.AbortTurns(bg, "b", nil)
		if err != nil {
			t.Fatal(status, err)
		}
		if !out.StatusSettled || out.AgentStatus != "idle" || e.runStatus() != "idle" {
			t.Fatal(status, out, e.runStatus())
		}
		if !slices.Equal(e.w.flushed, []string{"b"}) || !slices.Equal(e.w.forgotBlocked, []string{"r:b"}) {
			t.Fatal(status, e.w.flushed, e.w.forgotBlocked)
		}
		if e.w.status == 0 {
			t.Fatal(status, "bot status not emitted")
		}
	}
}

func TestAbortKeepsStuckStatusOnBusyOrAnswerableScreen(t *testing.T) {
	cases := map[string]struct {
		status string
		screen *paneState
	}{
		"busy thinking": {
			status: "working",
			screen: &paneState{transcript: []string{"⠂ Thinking…", "  esc to interrupt"}},
		},
		"open question": {
			status: "blocked",
			screen: &paneState{transcript: []string{"Choose an option", "❯ 1. Yes", "  2. No"}},
		},
	}
	for name, c := range cases {
		e := stuckEnv(t, c.status, c.screen)
		out, err := e.s.AbortTurns(bg, "b", nil)
		if err != nil {
			t.Fatal(name, err)
		}
		if out.StatusSettled || out.AgentStatus != c.status || e.runStatus() != c.status || len(e.w.flushed) != 0 {
			t.Fatal(name, out, e.runStatus(), e.w.flushed)
		}
	}
}
