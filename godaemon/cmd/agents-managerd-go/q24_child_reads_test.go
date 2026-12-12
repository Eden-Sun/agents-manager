package main

import (
	"encoding/json"
	"net/http"
	"testing"
	"testing/fstest"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/access"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/server"
)

var q24Paths = []string{
	"/api/search/messages",
	"/api/supervisor",
	"/api/supervisor/approvals",
	"/api/supervisor/assignments",
	"/api/supervisor/assignments/{id}",
	"/api/supervisor/build-inputs",
	"/api/supervisor/cli",
	"/api/supervisor/evidence",
	"/api/supervisor/handoff",
	"/api/supervisor/health",
	"/api/supervisor/herdr-maintenance",
	"/api/supervisor/inbox",
	"/api/supervisor/incidents",
	"/api/supervisor/leases",
	"/api/supervisor/maintenance/safety",
	"/api/supervisor/persona",
	"/api/supervisor/responder",
	"/api/supervisor/responder/persona",
	"/api/supervisor/state",
}

func TestQ24ChildReadsRequireTheAGMRole(t *testing.T) {
	e := b3Core(t)
	config := *deps.Current()
	config.Standalone = false
	deps.Configure(config)
	e.handler = server.New(fstest.MapFS{}, config.Upstream, func(*http.Request) bool { return false })
	t.Setenv(deps.ReadRoutesEnv, "")
	for _, route := range q24Paths {
		t.Run(route, func(t *testing.T) {
			path := b2Path("GET " + route)
			before := len(e.upstream)
			for _, method := range []string{http.MethodGet, http.MethodHead} {
				w := e.as(b1Proof(), method, path)
				if w.Code != http.StatusForbidden || len(e.upstream) != before {
					t.Fatalf("%s returned %d with %d upstream calls", method, w.Code, len(e.upstream)-before)
				}
				if method == http.MethodGet {
					var body struct {
						Reason string `json:"reason"`
						BotID  string `json:"bot_id"`
					}
					if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil || body.Reason != "role_required" || body.BotID != "b1-kid" {
						t.Fatalf("unexpected rejection: %s", w.Body)
					}
				}
			}
			w := e.as(map[string]string{"X-AM-Token": bp1UIToken}, http.MethodGet, path)
			if w.Code != http.StatusTeapot || len(e.upstream) != before+1 {
				t.Fatalf("user did not reach the configured reader: %d, %d upstream calls", w.Code, len(e.upstream)-before)
			}
		})
	}
}

func TestQ24ChildReadsValidateTheProofBeforeRefusing(t *testing.T) {
	e := b3Core(t)
	for _, tc := range []struct {
		name    string
		headers map[string]string
		status  int
	}{
		{"wrong token", b1Proof("X-AM-Child-Token", "q24-invalid"), http.StatusUnauthorized},
		{"partial", map[string]string{"X-AM-Child-Spawn-Id": "b1-spawn"}, http.StatusUnauthorized},
		{"mixed", b1Proof("X-AM-Token", bp1UIToken), http.StatusUnauthorized},
		{"valid", b1Proof(), http.StatusForbidden},
	} {
		t.Run(tc.name, func(t *testing.T) {
			before := len(e.upstream)
			w := e.as(tc.headers, http.MethodGet, "/api/supervisor/state")
			if w.Code != tc.status || len(e.upstream) != before {
				t.Fatalf("returned %d, want %d, with %d upstream calls", w.Code, tc.status, len(e.upstream)-before)
			}
		})
	}
	apibotExec(t, e.c, "UPDATE child_credentials SET state='pending'")
	if w := e.as(b1Proof(), http.MethodGet, "/api/supervisor/state"); w.Code != http.StatusConflict || len(e.upstream) != 0 {
		t.Fatalf("pending proof returned %d with %d upstream calls", w.Code, len(e.upstream))
	}
	deps.SetChildAuthenticator(nil)
	if w := e.as(b1Proof(), http.MethodGet, "/api/supervisor/state"); w.Code != http.StatusServiceUnavailable || len(e.upstream) != 0 {
		t.Fatalf("unwired auth returned %d with %d upstream calls", w.Code, len(e.upstream))
	}
}

func TestQ24ChildReadsAreRefusedOnTheProxyPaths(t *testing.T) {
	e := b3Core(t)
	upstream := deps.Current().Upstream
	for _, tc := range []struct {
		name, path string
		handler    http.Handler
	}{
		{"deferred", "/api/supervisor/state", buildHandler(fstest.MapFS{}, upstream, func(*http.Request) bool { return false }, func() access.State { return access.Deferred })},
		{"path cleanup", "/api/supervisor//state", server.New(fstest.MapFS{}, upstream, func(*http.Request) bool { return false })},
		{"standalone path cleanup", "/api/supervisor//state", server.Standalone(fstest.MapFS{}, upstream, func(*http.Request) bool { return false })},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e.handler = tc.handler
			before := len(e.upstream)
			w := e.as(b1Proof(), http.MethodGet, tc.path)
			if w.Code != http.StatusForbidden || len(e.upstream) != before {
				t.Fatalf("returned %d with %d upstream calls", w.Code, len(e.upstream)-before)
			}
			w = e.as(map[string]string{"X-AM-Token": bp1UIToken}, http.MethodGet, tc.path)
			if w.Code != http.StatusTeapot || len(e.upstream) != before+1 {
				t.Fatalf("user returned %d with %d upstream calls", w.Code, len(e.upstream)-before)
			}
		})
	}
	e.handler = server.ProxyOnly(upstream)
	before := len(e.upstream)
	w := e.as(b1Proof(), http.MethodGet, "/api/supervisor/q24-other")
	if w.Code != http.StatusForbidden || len(e.upstream) != before {
		t.Fatalf("unlisted route returned %d with %d upstream calls", w.Code, len(e.upstream)-before)
	}
}

func TestQ24PreservesLocalReadersAndOrdinaryBotAuthorization(t *testing.T) {
	e := b3Core(t)
	path := "/api/search/messages?q=q24"
	user := map[string]string{"X-AM-Token": bp1UIToken}
	if w := e.as(user, http.MethodGet, path); w.Code != http.StatusOK || len(e.upstream) != 0 {
		t.Fatalf("local user read returned %d with %d upstream calls", w.Code, len(e.upstream))
	}
	bot := map[string]string{"X-AM-Bot-Id": "b7-b", "X-AM-Bot-Token": "b7-token"}
	w := e.as(bot, http.MethodGet, path)
	var body map[string]string
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil || w.Code != http.StatusForbidden ||
		body["reason"] != "role_required" || body["bot_id"] != "b7-b" || len(e.upstream) != 0 {
		t.Fatalf("ordinary bot returned %d %s with %d upstream calls", w.Code, w.Body, len(e.upstream))
	}
}
