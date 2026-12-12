package start

import (
	"context"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

func TestAPIBotRestartIsRejectedWithAStableReason(t *testing.T) {
	for _, kind := range []string{"claude-api", "openai-api"} {
		t.Run(kind, func(t *testing.T) {
			e := newEnv(t, "")
			bot := e.bot("api", kind)
			run := db.NewULID()
			e.exec("INSERT INTO runs (id, bot_id, state, agent_status, started_at) VALUES (?,?,'running','working',?)", run, bot.ID, db.Now())
			e.exec("INSERT INTO conversations (id, bot_id, created_at) VALUES ('c',?,?)", bot.ID, db.Now())
			e.exec("INSERT INTO turns (id, conversation_id, run_id, origin, status, delivery, created_at) VALUES ('t','c',?,'web','in_flight','ok',?)", run, db.Now())
			for name, call := range map[string]func() error{
				"restart with": func() error {
					_, err := e.svc.RestartBotWith(context.Background(), bot.ID, ports.StartOpts{ResumeNative: true})
					return err
				},
				"restart fenced": func() error {
					_, err := e.svc.RestartBot(context.Background(), bot.ID, ports.StartOpts{}, nil)
					return err
				},
			} {
				r, _ := reasonBusy(t, call())
				if r != "api_bot_restart_unsupported" {
					t.Fatal(name, r)
				}
			}
			if e.runState(run) != "running" || e.values("SELECT status FROM turns WHERE id='t'")[0] != "in_flight" || e.count("SELECT count(*) FROM runs WHERE bot_id=?", bot.ID) != 1 {
				t.Fatal("a refused restart leaves the run and its turn as they were")
			}
			if n := len(e.sw.herdr.callsTo("agent.start")); n != 0 {
				t.Fatal("an API bot restart never reaches the CLI start", n)
			}
			if e.seen("stop_for_restart") != 0 || e.seen("hold:"+bot.ID) != 0 || len(e.rw.intents) != 0 {
				t.Fatal("nothing is stopped, held or recorded before the refusal", e.events, e.rw.intents)
			}
		})
	}
}
