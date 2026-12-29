package main

import (
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
)

func TestLiveFleetOperatorReadsAndWritesPickRulesButAnOrdinaryBotCannot(t *testing.T) {
	opts := liveFixture(t)
	cfg := "[server]\nlisten='127.0.0.1:45678'\n[agents]\nfleet_operators=['er-fleet']\n"
	if err := os.WriteFile(config.PathIn(opts.dataDir), []byte(cfg), 0600); err != nil {
		t.Fatal(err)
	}
	c, err := buildCoreForTest(t, opts)
	if err != nil {
		t.Fatal(err)
	}
	defer c.shutdown(nil)
	for _, stmt := range []string{
		"INSERT INTO projects(id,path,label,host,created_at) VALUES('er-p','/tmp/er-p','er-p','local','2026-01-01T00:00:00.000Z')",
		"INSERT INTO bots(id,project_id,name,kind,hook_token,created_at,managed_by) VALUES('er-fleet','er-p','er-fleet','claude','er-token','2026-01-01T00:00:00.000Z','user'),('er-plain','er-p','er-plain','claude','er-other','2026-01-01T00:00:00.000Z','user')",
	} {
		if _, err := c.conn.Exec(stmt); err != nil {
			t.Fatal(err)
		}
	}
	c.state.Startup.SetReady(true)
	handler := c.liveHandler(fstest.MapFS{"index.html": {Data: []byte("<!doctype html>")}})
	send := func(bot, token, method, path, body string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, "http://127.0.0.1:45678"+path, strings.NewReader(body))
		r.RemoteAddr = "127.0.0.1:1234"
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("X-AM-Bot-Id", bot)
		r.Header.Set("X-AM-Bot-Token", token)
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		return w
	}
	rule := `{"key":"claude","pool":"main","fields":{"use":"sparing"}}`
	calls := []struct{ method, path, body string }{
		{http.MethodPut, "/api/executor-rules", rule},
		{http.MethodGet, "/api/executor-rules", ""},
		{http.MethodGet, "/api/executor-rules/preview?project_id=er-p", ""},
		{http.MethodGet, "/api/executor-rules/shadow", ""},
	}
	for _, call := range calls {
		if w := send("er-plain", "er-other", call.method, call.path, call.body); w.Code != http.StatusForbidden {
			t.Errorf("ordinary bot %s %s = %d %s, want 403", call.method, call.path, w.Code, w.Body)
		}
		if w := send("er-fleet", "er-token", call.method, call.path, call.body); w.Code != http.StatusOK {
			t.Errorf("fleet operator %s %s = %d %s, want 200", call.method, call.path, w.Code, w.Body)
		}
	}
	if w := send("er-fleet", "er-token", http.MethodDelete, "/api/executor-rules?key=claude&pool=main", ""); w.Code != http.StatusForbidden {
		t.Errorf("fleet operator DELETE = %d %s, want 403", w.Code, w.Body)
	}
}
