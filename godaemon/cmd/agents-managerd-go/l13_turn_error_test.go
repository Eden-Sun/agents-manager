package main

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/turnerror"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

type l13ErrorPane struct {
	t     *testing.T
	reads int
}

func (*l13ErrorPane) PortMode() ports.Mode { return ports.ModeReplay }

func (p *l13ErrorPane) ReadRunPane(_ context.Context, bot ports.BotID, session *ports.SessionID, pane string, source ports.PaneReadSource, lines uint32) (*string, error) {
	p.reads++
	if bot != "b" || session == nil || *session != "test" || pane != "%1" || source != ports.PaneReadRecentUnwrapped || lines != 200 {
		p.t.Errorf("unexpected pane read: bot=%s session=%v pane=%s source=%s lines=%d", bot, session, pane, source, lines)
	}
	screen := "⏺ API Error: Connection lost mid-response.\n"
	return &screen, nil
}

func TestTurnErrorCaptureDoesNotWriteWithAMissingProjection(t *testing.T) {
	for _, missing := range []string{"Messages", "TurnChanged"} {
		t.Run(missing, func(t *testing.T) {
			c := shadowCore(t, nil)
			l3Exec(t, c, l3Seed+`
INSERT INTO turns (id, conversation_id, run_id, origin, status, delivery, created_at)
VALUES ('t1','c','r','web','in_flight','ok','2026-12-12T00:00:00.000Z');
`)
			pane := &l13ErrorPane{t: t}
			c.rt.RunPaneReader = pane
			host := turnErrHost{c: c, marks: c.lcErr.marks}
			if host.messages() == nil || c.events.in.TurnChanged == nil || c.rt.TurnEvents == nil {
				t.Fatal("capture dependencies must initially be wired")
			}
			want := "turn projection"
			if missing == "Messages" {
				c.lcRun.peers.Messages = nil
				c.lcObs.peers.messages = nil
				want = "messages service"
			} else {
				c.events.in.TurnChanged = nil
			}
			captured, err := turnerror.Capture(t.Context(), c.store, host, "b", "r")
			status := l3Rows(t, c, "SELECT status FROM turns WHERE id='t1'")
			msgs := l3Rows(t, c, "SELECT role FROM messages")
			errors := l3Rows(t, c, "SELECT turn_error FROM runs WHERE turn_error IS NOT NULL")
			if captured || err == nil || !strings.Contains(err.Error(), want) || pane.reads != 0 ||
				!slices.Equal(status, []string{"in_flight"}) || len(msgs) != 0 || len(errors) != 0 {
				t.Fatalf("captured=%v error=%v reads=%d status=%v messages=%v run errors=%v", captured, err, pane.reads, status, msgs, errors)
			}
		})
	}
}
