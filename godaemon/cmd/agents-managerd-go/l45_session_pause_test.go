package main

import (
	"slices"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/runners/events"
)

type l45Queue struct {
	events.QueueFlush
	flushed []string
}

func (q *l45Queue) FlushQueued(bot ports.BotID) {
	q.flushed = append(q.flushed, bot)
	q.QueueFlush.FlushQueued(bot)
}

func TestThePausedMenuOnlyRestoresItsOwnIdleRunAndClosesTheCapturedTurnFiveSecondsLater(t *testing.T) {
	for _, scenario := range []string{"idle", "pane changed", "status changed", "run ended", "next turn", "shutdown"} {
		t.Run(scenario, func(t *testing.T) {
			w := l12Core(t, l6Turn)
			t.Cleanup(func() { l12Stop(t, w) })
			q := &l45Queue{QueueFlush: w.events.in.Queue}
			w.events.in.Queue = q
			if err := w.bindEventInputs(); err != nil {
				t.Fatal(err)
			}
			pause := w.events.in.SessionPause.(*events.SessionPause)
			screen := func(s string) { w.pane.edit(func(p *l12Pane) { p.fixed = map[string]string{"%1": s} }) }
			screen(" Session paused\n  ❯ 1. Switch to Opus 4.8\n    2. Edit prompt and retry with Opus 5.5\n")
			run := l7Run(t, w.core, "r")
			if scenario == "pane changed" {
				l12Exec(t, w.core, "UPDATE runs SET pane_id='different' WHERE id='r'")
			}
			pause.Observe(t.Context(), run)
			status := func() string { return l7Run(t, w.core, "r").AgentStatus }
			if scenario == "pane changed" {
				if status() != "idle" {
					t.Fatal("stale pane blocked the run")
				}
			} else {
				if status() != "blocked" {
					t.Fatal("menu did not block the run")
				}
				pause.Observe(t.Context(), l7Run(t, w.core, "r"))
			}
			screen("❯ ")
			blocked := l7Run(t, w.core, "r")
			want := "idle"
			switch scenario {
			case "status changed":
				l12Exec(t, w.core, "UPDATE runs SET agent_status='working' WHERE id='r'")
				want = "working"
			case "run ended":
				l12Exec(t, w.core, "UPDATE runs SET state='exited' WHERE id='r'; INSERT INTO runs(id,bot_id,state,agent_status,pane_id,started_at) VALUES('next','b','running','working','%1','later')")
				want = "blocked"
			}
			pause.Observe(t.Context(), blocked)
			pause.Observe(t.Context(), blocked)
			if status() != want {
				t.Fatalf("status=%s, want %s", status(), want)
			}
			if scenario == "run ended" && l7Run(t, w.core, "next").AgentStatus != "working" {
				t.Fatal("replacement run changed")
			}
			if scenario == "pane changed" || want != "idle" {
				l12Want(t, "stale flush", q.flushed)
				if slices.Contains(w.state.Background.Unfinished(), "session paused turn close") {
					t.Fatal("stale close timer")
				}
			} else {
				l12Want(t, "flush", q.flushed, "b")
				l12Until(t, "five second timer", func() bool { return w.clock.count(5*time.Second) == 1 })
				if scenario == "next turn" {
					l12Exec(t, w.core, "UPDATE turns SET status='completed' WHERE id='t'; INSERT INTO turns(id,conversation_id,run_id,origin,status,delivery,created_at) VALUES('next','c','r','web','in_flight','ok','later')")
				}
				if scenario != "shutdown" {
					w.clock.pass(5*time.Second - time.Millisecond)
					if !slices.Contains(w.state.Background.Unfinished(), "session paused turn close") {
						t.Fatal("closed early")
					}
					w.clock.pass(time.Millisecond)
					l12Until(t, "close finished", func() bool { return !slices.Contains(w.state.Background.Unfinished(), "session paused turn close") })
				}
			}
			l12Stop(t, w)
			switch scenario {
			case "idle":
				l12Want(t, "closed", l6Turns(t, w), "t completed_fallback ok run=r")
			case "next turn":
				l12Want(t, "replacement", l6Turns(t, w), "t completed ok run=r", "next in_flight ok run=r")
			default:
				l12Want(t, "untouched", l6Turns(t, w), "t in_flight ok run=r")
			}
			l12Want(t, "keys", w.pane.keyed)
			l12Want(t, "text", w.pane.typed)
		})
	}
}
