package main

import (
	"context"
	"net/http"
	"os"
	"path/filepath"
	"testing"
)

const bp4Seed = `
INSERT INTO projects(id,path,label,host,mode,created_at) VALUES('bp4-p','/tmp/bp4','bp4','local','expert','t');
INSERT INTO bots(id,project_id,name,kind,hook_token,created_at,managed_by,role,model) VALUES
  ('bp4-mgr','bp4-p','bp4-mgr','claude','bp4-token-mgr','t','user','manager','claude-opus-5-5'),
  ('bp4-claude','bp4-p','bp4-claude','claude-api','bp4-token-claude','t','user','advisor','claude-opus-5-5'),
  ('bp4-openai','bp4-p','bp4-openai','openai-api','bp4-token-openai','t','user','advisor','gpt-6.2-sol');
INSERT INTO runs(id,bot_id,state,agent_status,pane_id,agent_name,started_at,runtime_role_policy) VALUES('bp4-run-mgr','bp4-mgr','running','idle','bp4-pane','bp4-agent','t','bp4-p:local:expert:manager');
`

const (
	bp4Capped = "[claude_api.api_bot]\ntotal_cap_usd = 1.0\ntotal_cap_since = \"2026-11-01T00:00:00Z\"\n\n[openai_api.api_bot]\ntotal_cap_usd = 2.5\ntotal_cap_since = \"2026-11-01T00:00:00Z\"\n"
	bp4Roomy  = "[claude_api.api_bot]\ntotal_cap_usd = 10.0\ntotal_cap_since = \"2026-11-01T00:00:00Z\"\n\n[openai_api.api_bot]\ntotal_cap_usd = 10.0\ntotal_cap_since = \"2026-11-01T00:00:00Z\"\n"
)

type bp4Env struct {
	*bp1Env
	config string
}

func bp4Core(t *testing.T) *bp4Env {
	t.Helper()
	e := &bp4Env{bp1Env: bp1Core(t)}
	e.config = filepath.Join(e.c.rt.RuntimeMeta.DataDir(), "config.toml")
	apibotExec(t, e.c, bp4Seed)
	for _, spent := range []struct {
		bot, provider string
		microusd      int64
	}{{"bp4-claude", "anthropic", 1_500_000}, {"bp4-openai", "openai", 2_600_000}} {
		apibotExec(t, e.c, "INSERT INTO api_bot_attempts(id,bot_id,generation,ordinal,request_hash,requested_speed,state,estimated_microusd,reserved_microusd,pricing_version,created_at,provider) VALUES(?,?,1,0,'h','standard','recorded',?,?,'v1','2026-11-02T00:00:00Z',?)",
			"bp4-spent-"+spent.bot, spent.bot, spent.microusd, spent.microusd, spent.provider)
	}
	return e
}

func (e *bp4Env) write(config string) {
	e.t.Helper()
	if err := os.RemoveAll(e.config); err != nil {
		e.t.Fatal(err)
	}
	if err := os.WriteFile(e.config, []byte(config), 0o600); err != nil {
		e.t.Fatal(err)
	}
}

func (e *bp4Env) consult(bot, crid string) (int, map[string]any) {
	e.t.Helper()
	w := e.post("/api/bots/"+bot+"/prompt", bp2Body("consult", crid, ""), bp1AsBot("bp4-mgr", "bp4-token-mgr"))
	return w.Code, e.json(w)
}

func (e *bp4Env) running(bot string) {
	e.t.Helper()
	apibotExec(e.t, e.c, "INSERT INTO runs(id,bot_id,state,agent_status,started_at) VALUES(?,?,'running','idle','t')", "bp4-run-"+bot, bot)
}

func (e *bp4Env) nothingStartedOrSent(bot string, runs int, deny int64) {
	e.t.Helper()
	if n := e.count("SELECT COUNT(*) FROM runs WHERE bot_id=?", bot); n != runs {
		e.t.Errorf("%d runs of %s, want %d: a refused request must not start it", n, bot, runs)
	}
	if turns, messages, sessions := e.count("SELECT COUNT(*) FROM turns"), e.count("SELECT COUNT(*) FROM messages"), e.count("SELECT COUNT(*) FROM api_bot_sessions"); turns+messages+sessions != 0 {
		e.t.Errorf("turns %d messages %d sessions %d, want nothing sent", turns, messages, sessions)
	}
	if n := e.c.deny.Calls(); n != deny {
		e.t.Errorf("a refused request reached outside %d times", n-deny)
	}
}

func TestAnAPIBotAtItsTotalCapIsNeitherStartedNorSentAndTheRequestFailsWithTheAmounts(t *testing.T) {
	for _, c := range []struct{ name, bot, reason string }{
		{"claude", "bp4-claude", "api_total_cap_reached:cap=1:spent=1.5"},
		{"openai", "bp4-openai", "api_total_cap_reached:cap=2.5:spent=2.6"},
	} {
		for _, running := range []bool{true, false} {
			name, runs := c.name+" stopped", 0
			if running {
				name, runs = c.name+" idle", 1
			}
			t.Run(name, func(t *testing.T) {
				e := bp4Core(t)
				e.write(bp4Capped)
				if running {
					e.running(c.bot)
				}
				deny := e.c.deny.Calls()
				code, v := e.consult(c.bot, "bp4-cap")
				if code != http.StatusAccepted || v["delivery"] != "failed" || v["error"] != c.reason || v["turn_id"] != nil {
					t.Fatalf("%d %v", code, v)
				}
				if e.count("SELECT COUNT(*) FROM relay_requests WHERE id=? AND state='failed' AND error=? AND to_turn_id IS NULL", v["request_id"], c.reason) != 1 {
					t.Fatal("the stored request must be failed with the cap and the amount spent")
				}
				e.nothingStartedOrSent(c.bot, runs, deny)
			})
		}
	}
}

func TestAPendingAPIBotRequestIsFailedByTheSweepOnceTheCapIsReached(t *testing.T) {
	e := bp4Core(t)
	e.write(bp4Roomy)
	e.running("bp4-claude")
	code, v := e.consult("bp4-claude", "bp4-later")
	if code != http.StatusAccepted || v["delivery"] != "pending" {
		t.Fatalf("below the cap the request is accepted and kept: %d %v", code, v)
	}
	e.write(bp4Capped)
	deny := e.c.deny.Calls()
	e.c.api.relay.deps.Sweep(context.Background())
	if e.count("SELECT COUNT(*) FROM relay_requests WHERE id=? AND state='failed' AND error='api_total_cap_reached:cap=1:spent=1.5'", v["request_id"]) != 1 {
		t.Fatalf("state %s", apibotScalar(t, e.c, "SELECT state||':'||COALESCE(error,'') FROM relay_requests WHERE id=?", v["request_id"]))
	}
	if n := e.count("SELECT COUNT(*) FROM runs WHERE bot_id='bp4-claude'"); n != 1 || e.count("SELECT COUNT(*) FROM turns t JOIN conversations c ON c.id=t.conversation_id WHERE c.bot_id='bp4-claude'") != 0 || e.c.deny.Calls() != deny {
		t.Fatal("the sweep neither starts nor prompts a capped bot")
	}
}

func TestAnUnreadableCapSettingRefusesTheAPIBotUntilItIsReadableAgain(t *testing.T) {
	for name, spoil := range map[string]func(e *bp4Env){
		"missing": func(e *bp4Env) {
			if err := os.RemoveAll(e.config); err != nil {
				e.t.Fatal(err)
			}
		},
		"blank":     func(e *bp4Env) { e.write(" \n\t\n") },
		"broken":    func(e *bp4Env) { e.write(bp4Roomy + "[claude_api\n") },
		"directory": func(e *bp4Env) { e.write(""); e.replaceWithDir() },
	} {
		for _, running := range []bool{true, false} {
			title, runs := name+" stopped", 0
			if running {
				title, runs = name+" idle", 1
			}
			t.Run(title, func(t *testing.T) {
				e := bp4Core(t)
				spoil(e)
				if running {
					e.running("bp4-claude")
				}
				deny := e.c.deny.Calls()
				attempts := e.count("SELECT COUNT(*) FROM api_bot_attempts WHERE bot_id='bp4-claude'")
				code, v := e.consult("bp4-claude", "bp4-unreadable")
				id, ok := v["request_id"].(string)
				if code != http.StatusAccepted || !ok || id == "" || v["delivery"] != "pending" {
					t.Fatalf("%d %v", code, v)
				}
				retryCode, retry := e.consult("bp4-claude", "bp4-unreadable")
				if retryCode != http.StatusOK || retry["request_id"] != id || e.count("SELECT COUNT(*) FROM relay_requests WHERE client_request_id='bp4-unreadable'") != 1 {
					t.Fatalf("retry=%d %v", retryCode, retry)
				}
				e.nothingStartedOrSent("bp4-claude", runs, deny)
				e.c.api.relay.deps.Sweep(context.Background())
				e.nothingStartedOrSent("bp4-claude", runs, deny)
				if got := e.count("SELECT COUNT(*) FROM api_bot_attempts WHERE bot_id='bp4-claude'"); got != attempts {
					t.Fatalf("attempts=%d, before=%d", got, attempts)
				}
				e.write(bp4Capped)
				e.c.api.relay.deps.Sweep(context.Background())
				if e.count("SELECT COUNT(*) FROM relay_requests WHERE client_request_id='bp4-unreadable' AND state='failed' AND error='api_total_cap_reached:cap=1:spent=1.5'") != 1 {
					t.Fatalf("once the settings are readable the request is settled by them, it is %s", apibotScalar(t, e.c, "SELECT state||':'||COALESCE(error,'') FROM relay_requests"))
				}
			})
		}
	}
}

func (e *bp4Env) replaceWithDir() {
	e.t.Helper()
	if err := os.Remove(e.config); err != nil {
		e.t.Fatal(err)
	}
	if err := os.Mkdir(e.config, 0o700); err != nil {
		e.t.Fatal(err)
	}
}
