package start

import (
	"context"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

func TestARestartThatNeedsAnEmptyComposerStopsNothingWhenItIsNot(t *testing.T) {
	opts := ports.StartOpts{RequireIdle: true, RequireEmptyComposer: true}
	for _, tc := range []struct {
		name, held, busy string
		unwired          bool
	}{
		{name: "draft", held: "composer_draft", busy: "composer_draft"},
		{name: "dialog", held: "composer_dialog", busy: "composer_dialog"},
		{name: "unreadable", held: "composer_unreadable", busy: "composer_unreadable"},
		{name: "no check wired", unwired: true, busy: "composer_unchecked"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newEnv(t, "")
			bot, run := e.botWithRun("user", "claude", "idle")
			if !tc.unwired {
				e.svc.SetComposerCheck(func(context.Context, db.Run, db.Bot) string { return tc.held })
			}
			_, err := e.svc.RestartBot(context.Background(), bot.ID, opts, nil)
			if r, busy := reasonBusy(t, err); r != "not_idle" || busy != tc.busy {
				t.Fatal(r, busy)
			}
			if r := e.activeRun(bot.ID); r == nil || r.ID != run || r.State != "running" {
				t.Fatal(r)
			}
			noInterrupt(t, e)
			if len(e.rw.intents) != 0 {
				t.Fatalf("intents: %v", e.rw.intents)
			}
		})
	}
}

func TestARestartWithAnEmptyComposerGoesAhead(t *testing.T) {
	e := newEnv(t, "")
	bot, run := e.botWithRun("user", "claude", "idle")
	asked := 0
	e.svc.SetComposerCheck(func(_ context.Context, r db.Run, _ db.Bot) string {
		if r.ID == run {
			asked++
		}
		return ""
	})
	got, err := e.svc.RestartBot(context.Background(), bot.ID, ports.StartOpts{RequireIdle: true, RequireEmptyComposer: true}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if got == run || asked != 1 || e.runState(run) != "stopped" {
		t.Fatal(got, asked, e.runState(run))
	}
}
