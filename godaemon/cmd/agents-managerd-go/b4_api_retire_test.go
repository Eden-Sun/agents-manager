package main

import (
	"database/sql"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

const b4Seed = `
INSERT INTO projects(id,path,label,host,created_at) VALUES('b4-p','/tmp/b4','b4','local','t');
INSERT INTO bots(id,project_id,name,kind,hook_token,managed_by,created_at) VALUES('b4-bot','b4-p','b4-bot','claude-api','b4-token','user','t'),('b4-other','b4-p','b4-other','claude-api','t','user','t');
INSERT INTO runs(id,bot_id,state,started_at) VALUES('b4-run','b4-bot','exited','t');
INSERT INTO conversations(id,bot_id,created_at) VALUES('b4-conv','b4-bot','t');
INSERT INTO turns(id,conversation_id,run_id,origin,status,delivery,created_at) VALUES('b4-turn','b4-conv','b4-run','web','completed','ok','2026-01-01T00:00:00.000Z');
INSERT INTO api_bot_sessions(id,bot_id,owner_run_id,owner_turn_id,generation,revision,checkpoint_json,created_at,updated_at,expires_at) VALUES('b4-session','b4-bot','b4-run','b4-turn',1,5000,'{}','2026-01-01T00:00:00.000Z','2026-01-01T00:00:00.000Z','2099-01-01T00:00:00.000Z');
INSERT INTO api_bot_join_receipts(session_id,bot_id,run_id,turn_id,generation,revision,outcome,final_text,state,created_at,processed_at) VALUES('b4-session','b4-bot','b4-run','b4-turn',1,5000,'completed','fixture','applied','2026-01-01T00:00:00.000Z','2026-01-01T00:00:00.000Z');
INSERT INTO messages(id,conversation_id,turn_id,role,content,source,created_at) VALUES('b4-message','b4-conv','b4-turn','assistant','fixture','transcript','2026-01-01T00:00:00.000Z');
`

type b4Env struct{ *w72Env }

func b4Core(t *testing.T) *b4Env {
	t.Helper()
	e := &bp4Env{bp1Env: bp1Core(t)}
	apibotExec(t, e.c, b4Seed)
	e.openAPIGate()
	return &b4Env{&w72Env{bp1Env: e.bp1Env}}
}

func (e *b4Env) retire(bot, body string) *httptest.ResponseRecorder {
	return e.send(http.MethodPost, "/api/bots/"+bot+"/api-session/retire", body)
}

func (e *b4Env) want(what string, w *httptest.ResponseRecorder, code int, field, value string, sessions int, quarantined bool) {
	e.t.Helper()
	if v := e.json(w); w.Code != code || v[field] != value {
		e.t.Errorf("%s: %d %s, want %d with %s %q", what, w.Code, w.Body, code, field, value)
	}
	if n := e.count("SELECT COUNT(*) FROM api_bot_sessions WHERE id='b4-session'"); n != sessions {
		e.t.Errorf("%s: %d sessions are left, want %d", what, n, sessions)
	}
	if got := e.c.apibot.runtime.ExplicitRetireQuarantined("b4-bot"); got != quarantined {
		e.t.Errorf("%s: quarantined %v, want %v", what, got, quarantined)
	}
}

const b4Target = `{"session_id":"b4-session","generation":1}`

func TestRetiringASessionClearsExactlyTheNamedOne(t *testing.T) {
	e := b4Core(t)
	for _, tc := range []struct {
		what, bot, body string
		code            int
		field, value    string
	}{
		{"another generation", "b4-bot", `{"session_id":"b4-session","generation":2}`, http.StatusConflict, "reason", "api_fresh_target_mismatch"},
		{"an unknown session", "b4-bot", `{"session_id":"nope","generation":1}`, http.StatusNotFound, "reason", "api_session_not_found"},
		{"another bot's session", "b4-other", b4Target, http.StatusNotFound, "reason", "api_session_not_found"},
		{"no generation", "b4-bot", `{"session_id":"b4-session"}`, http.StatusBadRequest, "message", "api_fresh_target_required"},
	} {
		e.want(tc.what, e.retire(tc.bot, tc.body), tc.code, tc.field, tc.value, 1, false)
	}
	w := e.post("/api/bots/b4-bot/api-session/retire", b4Target, bp1AsBot("b4-bot", "b4-token"))
	e.want("the bot itself", w, http.StatusForbidden, "reason", "user_only", 1, false)
	e.want("the exact target", e.retire("b4-bot", b4Target), http.StatusOK, "result", "cleared", 0, false)
	if e.count("SELECT COUNT(*) FROM messages WHERE id='b4-message'") != 1 {
		t.Error("the transcript must survive the session")
	}
	e.want("the same target again", e.retire("b4-bot", b4Target), http.StatusNotFound, "reason", "api_session_not_found", 0, false)
}

func TestARetireWhoseOutcomeIsUnknownKeepsTheBotQuarantined(t *testing.T) {
	for name, ddl := range map[string][]string{
		"the rollback failed": {"CREATE TRIGGER b4_fault BEFORE DELETE ON api_bot_sessions BEGIN SELECT RAISE(ROLLBACK,'disk I/O error'); END"},
		"the commit failed": {"CREATE TABLE b4_parent(id INTEGER PRIMARY KEY)",
			"CREATE TABLE b4_child(parent INTEGER REFERENCES b4_parent(id) DEFERRABLE INITIALLY DEFERRED)",
			"CREATE TRIGGER b4_fault AFTER DELETE ON api_bot_sessions BEGIN INSERT INTO b4_child(parent) VALUES(7); END"},
	} {
		t.Run(name, func(t *testing.T) {
			e := b4Core(t)
			for _, stmt := range ddl {
				l3DDL(t, e.c, stmt)
			}
			e.want("the failed retire", e.retire("b4-bot", b4Target), http.StatusBadGateway, "message", "api_retire_unconfirmed", 1, true)
			l3DDL(t, e.c, "DROP TRIGGER b4_fault")
			e.want("a retry", e.retire("b4-bot", b4Target), http.StatusBadGateway, "message", "api_retire_unconfirmed", 1, true)
		})
	}
}

func TestARetireRolledBackCleanlyMayBeTriedAgain(t *testing.T) {
	e := b4Core(t)
	l3DDL(t, e.c, "CREATE TRIGGER b4_fault BEFORE DELETE ON api_bot_sessions BEGIN SELECT RAISE(ABORT,'disk I/O error'); END")
	e.want("the refused write", e.retire("b4-bot", b4Target), http.StatusBadGateway, "message", "api_retire_storage", 1, false)
	l3DDL(t, e.c, "DROP TRIGGER b4_fault")
	e.want("the retry", e.retire("b4-bot", b4Target), http.StatusOK, "result", "cleared", 0, false)
}

func TestASessionThatMovedOnAfterTheChecksIsNotRetired(t *testing.T) {
	e := b4Core(t)
	file := l3Rows(t, e.c, "SELECT file FROM pragma_database_list WHERE name='main'")[0]
	raw, err := sql.Open("sqlite", "file:"+file+"?_pragma=busy_timeout(10000)")
	if err != nil {
		t.Fatal(err)
	}
	defer raw.Close()
	holder, err := raw.Conn(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer holder.Close()
	for _, stmt := range []string{"BEGIN IMMEDIATE", "UPDATE api_bot_sessions SET generation=2 WHERE id='b4-session'"} {
		if _, err := holder.ExecContext(t.Context(), stmt); err != nil {
			t.Fatal(err)
		}
	}
	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() { answered <- e.retire("b4-bot", b4Target) }()
	for deadline := time.Now().Add(20 * time.Second); !e.c.apibot.runtime.ExplicitRetireQuarantined("b4-bot"); time.Sleep(time.Millisecond) {
		if len(answered) > 0 || time.Now().After(deadline) {
			t.Fatal("the retire never reached its transaction")
		}
	}
	if _, err := holder.ExecContext(t.Context(), "COMMIT"); err != nil {
		t.Fatal(err)
	}
	e.want("the moved session", <-answered, http.StatusBadGateway, "message", "api_retire_unconfirmed", 1, false)
}

func TestARetireThatCouldNotStopTheBotIsRefusedBeforeTheCore(t *testing.T) {
	e := b4Core(t)
	for _, dep := range []string{"lcRun", "lcRun.peers.Messages", "lcRun.peers.StopAPIBots", "events.project"} {
		restore := e.absent(dep)
		w := e.retire("b4-bot", b4Target)
		restore()
		e.want("without "+dep, w, http.StatusServiceUnavailable, "what", dep, 1, false)
	}
	e.want("with all of them", e.retire("b4-bot", b4Target), http.StatusOK, "result", "cleared", 0, false)
}
