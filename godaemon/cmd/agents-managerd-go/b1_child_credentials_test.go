package main

import (
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/runners/relay"
)

const b1Seed = `
INSERT INTO bots(id,project_id,name,kind,hook_token,created_at,managed_by,parent_bot_id) VALUES('b1-kid','b7-p','b1-kid','claude','b1-kid-token','t','child','b7-b'),('b1-kin','b7-p','b1-kin','claude','t','t','child','b7-b');
INSERT INTO runs(id,bot_id,state,agent_status,pane_id,agent_name,herdr_session,native_session_id,started_at) VALUES('b1-run','b1-kid','running','idle','b1-pane','b1-kid','b7','b1-native','t');
INSERT INTO projects(id,path,label,host,created_at) VALUES('b1-far','/tmp/b1-far','b1-far','local','t');
INSERT INTO bots(id,project_id,name,kind,hook_token,created_at,managed_by) VALUES('b1-stranger','b1-far','b1-stranger','claude','t','t','user');
INSERT INTO child_credentials(spawn_id,token_hash,parent_bot_id,child_name,host,herdr_session,pane_id,child_bot_id,run_id,state,created_at,expires_at) VALUES('b1-spawn','%s','b7-b','b1-kid','local','b7','b1-pane','b1-kid','b1-run','active','t','%s');
`

type b1Env struct{ *b7Env }

func b1Core(t *testing.T) *b1Env {
	t.Helper()
	e := &b1Env{b7Core(t)}
	apibotExec(t, e.c, fmt.Sprintf(b1Seed, relay.HashChildToken("b1-token"), db.IsoIn(900)))
	e.agent("b1-native")
	t.Setenv(deps.P2GroupsEnv, "core,bot-ops,lineage,schedules,ledger,peers,projects")
	return e
}

func (e *b1Env) agent(native string) {
	kind := "id"
	e.pane.SetAgent(ports.HerdrAgentInfo{Name: "b1-kid", PaneID: "b1-pane", AgentSession: &ports.HerdrAgentSession{Kind: &kind, Value: native}})
}

func (e *b1Env) as(header map[string]string, method, path string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, "http://127.0.0.1"+path, strings.NewReader("{}"))
	r.Header.Set("Content-Type", "application/json")
	for k, v := range header {
		r.Header.Set(k, v)
	}
	w := httptest.NewRecorder()
	e.handler.ServeHTTP(w, r)
	return w
}

func b1Proof(extra ...string) map[string]string {
	h := map[string]string{"X-AM-Child-Spawn-Id": "b1-spawn", "X-AM-Child-Token": "b1-token"}
	for i := 0; i < len(extra); i += 2 {
		h[extra[i]] = extra[i+1]
	}
	return h
}

func (e *b1Env) state() string {
	e.t.Helper()
	return l3Rows(e.t, e.c, "SELECT state FROM child_credentials WHERE spawn_id='b1-spawn'")[0]
}

func TestAChildCredentialIsCheckedAgainstEveryPartOfItsSpawn(t *testing.T) {
	exec := func(stmt string) func(*b1Env) { return func(e *b1Env) { apibotExec(e.t, e.c, stmt) } }
	for name, tc := range map[string]struct {
		damage func(*b1Env)
		code   int
		error  string
		state  string
	}{
		"nothing is wrong":                  {nil, http.StatusOK, "", "active"},
		"the spawn is not registered yet":   {exec("UPDATE child_credentials SET state='pending'"), http.StatusConflict, "child_not_registered", "pending"},
		"the spawn expired unregistered":    {exec("UPDATE child_credentials SET state='pending',expires_at='" + db.IsoIn(-1) + "'"), http.StatusUnauthorized, "", "revoked"},
		"the credential was revoked":        {exec("UPDATE child_credentials SET state='revoked'"), http.StatusUnauthorized, "", "revoked"},
		"the project moved to another host": {exec("UPDATE projects SET host='elsewhere' WHERE id='b7-p'"), http.StatusUnauthorized, "", "revoked"},
		"the run is in another session":     {exec("UPDATE runs SET herdr_session='other' WHERE id='b1-run'"), http.StatusUnauthorized, "", "active"},
		"the run is in another pane":        {exec("UPDATE runs SET pane_id='other' WHERE id='b1-run'"), http.StatusUnauthorized, "", "active"},
		"the run was replaced":              {exec("UPDATE child_credentials SET run_id='older'"), http.StatusUnauthorized, "", "active"},
		"the run stopped":                   {exec("UPDATE runs SET state='stopped' WHERE id='b1-run'"), http.StatusUnauthorized, "", "revoked"},
		"the child belongs to someone else": {exec("UPDATE bots SET parent_bot_id='b1-stranger' WHERE id='b1-kid'"), http.StatusUnauthorized, "", "revoked"},
		"the parent was deleted":            {exec("UPDATE bots SET deleted_at='t' WHERE id='b7-b'"), http.StatusUnauthorized, "", "active"},
		"another agent sits in the pane":    {func(e *b1Env) { e.agent("someone-else") }, http.StatusUnauthorized, "", "revoked"},
		"the agent cannot be recognised":    {func(e *b1Env) { e.agent("") }, http.StatusServiceUnavailable, "", "active"},
		"the run has no session to compare": {exec("UPDATE runs SET native_session_id=NULL WHERE id='b1-run'"), http.StatusServiceUnavailable, "", "active"},
		"herdr does not answer":             {func(e *b1Env) { e.pane.SetErr(errors.New("no socket")) }, http.StatusServiceUnavailable, "", "active"},
	} {
		t.Run(name, func(t *testing.T) {
			e := b1Core(t)
			if tc.damage != nil {
				tc.damage(e)
			}
			w := e.as(b1Proof(), http.MethodGet, "/api/state")
			if w.Code != tc.code || !strings.Contains(w.Body.String(), tc.error) {
				t.Errorf("%d %s, want %d %s", w.Code, w.Body, tc.code, tc.error)
			}
			if got := e.state(); got != tc.state {
				t.Errorf("the credential is %s, want %s", got, tc.state)
			}
		})
	}
}

func TestAChildCredentialIsNeverMixedOrHalfGiven(t *testing.T) {
	e := b1Core(t)
	for name, header := range map[string]map[string]string{
		"with the ui token":      b1Proof("X-AM-Token", bp1UIToken),
		"with a bot id":          b1Proof("X-AM-Bot-Id", "b7-b"),
		"with a bot token":       b1Proof("X-AM-Bot-Token", "b7-token"),
		"with a whole bot proof": b1Proof("X-AM-Bot-Id", "b7-b", "X-AM-Bot-Token", "b7-token"),
		"with a service":         b1Proof("X-AM-Service-Id", "daemon-swap", "X-AM-Service-Token", "x"),
		"no token":               {"X-AM-Child-Spawn-Id": "b1-spawn"},
		"no spawn id":            {"X-AM-Child-Token": "b1-token"},
		"an empty token":         b1Proof("X-AM-Child-Token", ""),
		"another token":          b1Proof("X-AM-Child-Token", "b1-other"),
		"the stored hash":        b1Proof("X-AM-Child-Token", relay.HashChildToken("b1-token")),
		"an unknown spawn":       b1Proof("X-AM-Child-Spawn-Id", "nope"),
		"half, with the ui":      {"X-AM-Child-Spawn-Id": "b1-spawn", "X-AM-Token": bp1UIToken},
		"half, with a bot proof": {"X-AM-Child-Token": "b1-token", "X-AM-Bot-Id": "b7-b", "X-AM-Bot-Token": "b7-token"},
	} {
		if w := e.as(header, http.MethodGet, "/api/state"); w.Code != http.StatusUnauthorized {
			t.Errorf("%s: %d %s", name, w.Code, w.Body)
		}
	}
	if w := e.as(b1Proof(), http.MethodGet, "/api/state"); w.Code != http.StatusOK || e.state() != "active" {
		t.Errorf("a refused proof must not spend the credential: %d %s, %s", w.Code, w.Body, e.state())
	}
}

func TestAChildIsNeverTakenForTheUserOrItsParent(t *testing.T) {
	e := b1Core(t)
	before := e.bots() + e.rows()
	for _, tc := range []struct{ method, path, reason string }{
		{http.MethodGet, "/api/panes", "user_only"},
		{http.MethodGet, "/api/settings/auto-update", "user_only"},
		{http.MethodGet, "/api/bots/b1-kid/api_fresh_target", "user_only"},
		{http.MethodPost, "/api/bots/b1-kid/start", "child_scope_denied"},
		{http.MethodPost, "/api/bots/b1-kid/stop", "child_scope_denied"},
		{http.MethodPatch, "/api/bots/b1-kid", "child_scope_denied"},
		{http.MethodPatch, "/api/projects/b7-p", "child_scope_denied"},
		{http.MethodDelete, "/api/bots/b1-kid", "child_scope_denied"},
		{http.MethodPost, "/api/bots/b7-b/credential/rotate", "child_scope_denied"},
		{http.MethodPut, "/api/bots/b1-kid/role", "child_scope_denied"},
	} {
		forwarded := len(e.upstream)
		w := e.as(b1Proof(), tc.method, tc.path)
		if w.Code != http.StatusForbidden || !strings.Contains(w.Body.String(), tc.reason) || len(e.upstream) != forwarded {
			t.Errorf("%s %s: %d %s (forwarded %v)", tc.method, tc.path, w.Code, w.Body, len(e.upstream) != forwarded)
		}
	}
	if after := e.bots() + e.rows(); after != before {
		t.Errorf("a refused child changed something:\n%s\nwas\n%s", after, before)
	}
}

func (e *b1Env) bots() string {
	return strings.Join(l3Rows(e.t, e.c, "SELECT id||'|'||name||'|'||hook_token||'|'||COALESCE(role,'')||'|'||COALESCE(deleted_at,'') FROM bots ORDER BY id"), "\n")
}
