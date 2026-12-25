package apierrnudge

import (
	"context"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/agentrelay"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/turnerror"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports/portstest"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/testdb"
)

const factsSeed = `
INSERT INTO projects (id, path, label, host, created_at) VALUES ('p1','/p1','p1','local','t');
INSERT INTO bots (id, project_id, name, kind, hook_token, created_at) VALUES ('b1','p1','hooky','claude','h1','t');
INSERT INTO runs (id, bot_id, state, agent_status, pane_id, started_at, turn_error) VALUES ('r1','b1','running','idle','w1:p1','t','API Error: Connection lost mid-response.');
INSERT INTO conversations (id, bot_id, created_at) VALUES ('c1','b1','t');
INSERT INTO turns (id, conversation_id, run_id, origin, status, delivery, created_at) VALUES ('t0','c1','r1','web','failed','ok','2026-01-01T00:00:00Z');
INSERT INTO turns (id, conversation_id, run_id, origin, status, delivery, created_at, client_request_id) VALUES ('t1','c1','r1','web','failed','ok','2026-01-01T00:00:01Z','api-error-nudge:t0');
`

func TestFactsReadTheLatestTurnAndTheVerdictInputs(t *testing.T) {
	store, _ := testdb.ShadowStore(t, factsSeed)
	hold := time.Unix(1, 0)
	f := Facts{DB: store, HoldOf: func(string) *time.Time { return &hold }}
	arm, err := f.ArmFacts(context.Background(), "b1", "r1")
	if err != nil || arm == nil {
		t.Fatal(arm, err)
	}
	if arm.BotKind != "claude" || arm.BotName != "hooky" || arm.TurnID != "t1" || arm.CRID == nil || *arm.CRID != "api-error-nudge:t0" || arm.TurnError == nil {
		t.Fatalf("%+v", arm)
	}
	in, err := f.VerdictInput(context.Background(), "b1", Armed{RunID: "r1", TurnID: "t1"})
	if err != nil || in.Run == nil || in.Run.ID != "r1" || in.InFlight || in.Queued != 0 || in.LastTurnID == nil || *in.LastTurnID != "t1" || in.HoldAt != &hold {
		t.Fatalf("%+v %v", in, err)
	}
	if none, err := f.ArmFacts(context.Background(), "nope", "r1"); err != nil || none != nil {
		t.Fatal(none, err)
	}
}

func TestTheNudgeCreatesTheConversationWhenTheBotHasNone(t *testing.T) {
	store, _ := testdb.ShadowStore(t, `
INSERT INTO projects (id, path, label, host, created_at) VALUES ('p1','/p1','p1','local','t');
INSERT INTO bots (id, project_id, name, kind, hook_token, created_at) VALUES ('b2','p1','fresh','claude','h2','t');
`)
	var gotConv string
	s := Wire{
		DB:    store,
		Clock: portstest.NewFakeClock(1_790_000_000_000),
		QueueNudge: func(_ context.Context, conv, bot, _, crid, from string) (string, error) {
			gotConv = conv
			if bot != "b2" || crid != CRIDPrefix+"t9" || from != agentrelay.DaemonSender {
				t.Fatal(bot, crid, from)
			}
			return "n1", nil
		},
		FlushQueue: func(ports.BotID) {},
	}.Service()
	if _, err := s.d.QueueNudge(context.Background(), "b2", "x", CRIDPrefix+"t9"); err != nil {
		t.Fatal(err)
	}
	if gotConv == "" {
		t.Fatal("a conversation is created for a bot that has none")
	}
	again, err := turnerror.EnsureConversation(context.Background(), store, "b2")
	if err != nil || again != gotConv {
		t.Fatal("the created conversation is reused", again, gotConv, err)
	}
}

func TestAnErrorOnAnOlderMessageSentAfterASendNowIsStillTheOneNudged(t *testing.T) {
	const sentNow = "INSERT INTO turns (id, conversation_id, run_id, origin, status, delivery, created_at, delivered_at) VALUES ('newer','c1','r1','web','completed','ok','2026-01-01T00:00:09Z','2026-01-01T00:00:10Z');"
	for name, older := range map[string]string{
		"still in flight": "INSERT INTO turns (id, conversation_id, run_id, origin, status, delivery, created_at) VALUES ('older','c1','r1','web','in_flight','pending','2026-01-01T00:00:05Z');",
		"already closed":  "INSERT INTO turns (id, conversation_id, run_id, origin, status, delivery, created_at, delivered_at) VALUES ('older','c1','r1','web','failed','ok','2026-01-01T00:00:05Z','2026-01-01T00:00:20Z');",
	} {
		t.Run(name, func(t *testing.T) {
			store, _ := testdb.ShadowStore(t, factsSeed+sentNow+older)
			f := Facts{DB: store}
			arm, err := f.ArmFacts(context.Background(), "b1", "r1")
			if err != nil || arm == nil || arm.TurnID != "older" {
				t.Fatalf("%+v %v", arm, err)
			}
			armed := Armed{RunID: "r1", TurnID: arm.TurnID}
			in, err := f.VerdictInput(context.Background(), "b1", armed)
			if err != nil || in.LastTurnID == nil || *in.LastTurnID != "older" {
				t.Fatalf("%+v %v", in, err)
			}
			if name == "already closed" {
				if err := Verdict(armed, in); err != nil {
					t.Fatal("the nudge was skipped", err)
				}
			}
		})
	}
}
