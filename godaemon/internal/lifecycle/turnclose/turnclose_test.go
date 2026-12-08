package turnclose

import (
	"context"
	"database/sql"
	"slices"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/agentrelay"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/compacting"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports/portstest"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/testdb"
)

var ctx = context.Background()

type emitter []string

func (e *emitter) EmitBotStatus(_ context.Context, bot string) { *e = append(*e, bot) }

func TestEndCompactingPushesStatusOnlyWhenAMarkWasDropped(t *testing.T) {
	marks, events := compacting.New(), &emitter{}
	EndCompacting(ctx, marks, events, "r", "b")
	marks.Begin("r", portstest.NewFakeClock(0).Now())
	EndCompacting(ctx, marks, events, "r", "b")
	if !slices.Equal(*events, emitter{"b"}) {
		t.Fatal(*events)
	}
}

func TestLoginAndLimitFollowTheReply(t *testing.T) {
	log := portstest.NewCallLog()
	svc := portstest.NewFakeTurnCloseServices(log)
	for _, c := range []struct{ kind, reply string }{
		{"claude", "Not logged in · Please run /login"},
		{"claude", "done"},
		{"claude", "  "},
		{"grok", "done"},
		{"codex", "401 Unauthorized"},
	} {
		if err := LoginAfterReply(ctx, svc, c.kind, "b", c.reply, nil); err != nil {
			t.Fatal(err)
		}
	}
	for _, c := range []struct{ kind, reply string }{{"claude", "done"}, {"codex", " "}, {"codex", "done"}} {
		if err := ClearCodexLimitAfterReply(ctx, svc, c.kind, "b", c.reply); err != nil {
			t.Fatal(err)
		}
	}
	var got []string
	for _, c := range log.Snapshot() {
		got = append(got, c.Method)
	}
	if !slices.Equal(got, []string{"auth_failure", "ok", "auth_failure", "clear_limit"}) {
		t.Fatal(got)
	}
}

const seed = `
INSERT INTO projects (id, path, label, host, created_at) VALUES ('p','/p','p','m4p','t');
INSERT INTO bots (id, project_id, name, kind, hook_token, created_at) VALUES ('b','p','b','claude','h1','t'),('s','p','s','claude','h2','t');
INSERT INTO conversations (id, bot_id, created_at) VALUES ('c','b','t'),('cs','s','t');
INSERT INTO runs (id, bot_id, state, agent_status, started_at) VALUES ('r','b','running','idle','t');
INSERT INTO turns (id, conversation_id, origin, status, delivery, created_at, delivered_at, completed_at) VALUES
 ('old','cs','web','completed','ok','2026-01-01T00:00:00.000Z',NULL,'2026-01-01T00:01:00.000Z'),
 ('queued-then-sent','cs','web','completed','ok','2026-01-01T00:00:30.000Z','2026-01-01T00:02:00.000Z','2026-01-01T00:03:00.000Z'),
 ('waiting','cs','web','queued','pending','2026-01-01T00:00:00.000Z',NULL,NULL);
`

func open(t *testing.T) (*db.CoreStore, *sql.DB) {
	t.Helper()
	store, path := testdb.ShadowStore(t, seed)
	raw, err := sql.Open("sqlite", "file:"+path+"?_pragma=busy_timeout(10000)")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { raw.Close() })
	return store, raw
}

func TestAnExternalTurnCarriesTheRelaySenderOfItsEcho(t *testing.T) {
	store, raw := open(t)
	relays := agentrelay.New(portstest.NewFakeClock(0))
	turn := "old"
	relays.Announce("m4p", "s", "r", "請幫我看一下這個失敗的測試", &turn)
	run := &db.Run{ID: "r", BotID: "b"}
	var first, second db.Message
	if err := store.Write(ctx, func(q db.CoreConn) (err error) {
		if err = InsertExternalTurn(ctx, q, "ext", "c", "r", nil); err != nil {
			return err
		}
		if first, err = InsertUserEcho(ctx, q, relays, run, "c", "ext", "請幫我看一下這個失敗的測試", "hook"); err != nil {
			return err
		}
		second, err = InsertUserEcho(ctx, q, relays, nil, "c", "ext", "使用者打的字", "terminal_fallback")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if first.RelayFrom == nil || *first.RelayFrom != "s" || second.RelayFrom != nil {
		t.Fatal(first.RelayFrom, second.RelayFrom)
	}
	var relayTurn, origin, status string
	if err := raw.QueryRow("SELECT m.relay_turn_id, t.origin, t.status FROM messages m JOIN turns t ON t.id=m.turn_id WHERE m.id=?", first.ID).Scan(&relayTurn, &origin, &status); err != nil {
		t.Fatal(err)
	}
	if relayTurn != "old" || origin != "external" || status != "in_flight" {
		t.Fatal(relayTurn, origin, status)
	}
}

func TestSenderTurnAtFollowsDeliveryNotCreation(t *testing.T) {
	store, _ := open(t)
	for at, want := range map[string]string{
		"2026-01-01T00:00:45.000Z":  "old",
		"2026-01-01T00:01:30.000Z":  "",
		"2026-01-01T00:02:30+00:00": "queued-then-sent",
	} {
		var got *string
		if err := store.Read(func(q db.CoreConn) (err error) {
			got, err = SenderTurnAt(ctx, q, "s", at)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		if (got == nil) != (want == "") || (got != nil && *got != want) {
			t.Error(at, got, want)
		}
	}
}
