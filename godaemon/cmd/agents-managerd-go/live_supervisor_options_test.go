package main

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"testing/fstest"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps"
)

func TestLiveSupervisorOptionsAreRefusedBeforeAnyForward(t *testing.T) {
	opts := liveFixture(t)
	c, err := buildCoreForTest(t, opts)
	if err != nil {
		t.Fatal(err)
	}
	defer c.shutdown(nil)
	if _, err := c.conn.Exec("INSERT INTO projects(id,path,label,host,created_at) VALUES('x7-p','/tmp/x7','x7','local','t')"); err != nil {
		t.Fatal(err)
	}
	if _, err := c.conn.Exec("INSERT INTO bots(id,project_id,name,kind,hook_token,created_at,managed_by) VALUES('x7-bot','x7-p','x7-bot','claude','x7-token','t','user')"); err != nil {
		t.Fatal(err)
	}
	c.state.Startup.SetReady(true)
	d := *deps.Current()
	forwards := 0
	d.Upstream = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		forwards++
		w.WriteHeader(http.StatusTeapot)
	})
	deps.Configure(d)
	t.Cleanup(deps.Reset)
	h := c.liveHandler(fstest.MapFS{})
	paths := []string{
		"/api/supervisor",
		"/api/supervisor/approvals",
		"/api/supervisor/incidents",
		"/api/supervisor/responder",
		"/api/supervisor/persona",
		"/api/supervisor/handoff",
	}
	for _, path := range paths {
		for _, who := range []struct {
			name   string
			want   int
			header map[string]string
		}{
			{"anonymous", http.StatusUnauthorized, nil},
			{"bot", http.StatusForbidden, map[string]string{"X-AM-Bot-Id": "x7-bot", "X-AM-Bot-Token": "x7-token"}},
		} {
			req := httptest.NewRequest(http.MethodOptions, "http://127.0.0.1:45678"+path, nil)
			req.RemoteAddr = "127.0.0.1:43210"
			for k, v := range who.header {
				req.Header.Set(k, v)
			}
			rec := httptest.NewRecorder()
			before := forwards
			h.ServeHTTP(rec, req)
			if rec.Code != who.want {
				t.Errorf("OPTIONS %s as %s: status %d, want %d (body %q)", path, who.name, rec.Code, who.want, rec.Body.String())
			}
			if forwards != before {
				t.Errorf("OPTIONS %s as %s: forwarded to upstream %d time(s)", path, who.name, forwards-before)
			}
		}
	}
}
