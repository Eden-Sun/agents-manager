package main

import (
	"context"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/transcript"
)

type l42Host struct {
	transcript.Host
	loads int
}

func (h *l42Host) AgyHome(context.Context, transcript.BotRow, transcript.RunRow) (string, bool, error) {
	h.loads++
	return "", false, nil
}

func TestL42AMissingOrMovedBotCannotBindAnAgySession(t *testing.T) {
	c := shadowCore(t, nil)
	seedTurnBot(t, c, "UPDATE projects SET host='local'; UPDATE bots SET kind='agy',identity=NULL")
	rt, err := c.lcObs.hooks.runtime()
	if err != nil {
		t.Fatal(err)
	}
	h := &l42Host{Host: rt.transcript.H}
	rt.transcript.H = h
	for _, tc := range []struct{ id, host, want string }{
		{"gone", "local", "bot `gone` is gone"},
		{"b", "previous", "bot `b` moved from `previous` to `local`"},
	} {
		t.Run(tc.id, func(t *testing.T) {
			err := (scheduleAgySessions{c}).BindAgySession(t.Context(), db.Run{ID: "r", BotID: tc.id}, tc.host)
			if err == nil || err.Error() != tc.want || h.loads != 0 {
				t.Fatalf("err=%v loads=%d", err, h.loads)
			}
		})
	}
}
