//go:build unix

package main

import (
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/herdr"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/runners/relay"
)

func q24Formal(t *testing.T, prefix string) (http.Handler, *cutRust) {
	t.Helper()
	home, err := os.MkdirTemp("/tmp", "q24-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(home) })
	t.Setenv("HOME", home)
	socket := herdr.SessionSocket(home, "b7")
	if err := os.MkdirAll(filepath.Dir(socket), 0o700); err != nil {
		t.Fatal(err)
	}
	listener, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			_ = conn.SetDeadline(time.Now().Add(3 * time.Second))
			var req struct {
				ID     string `json:"id"`
				Method string `json:"method"`
			}
			if json.NewDecoder(conn).Decode(&req) == nil && req.Method == "agent.list" {
				_ = json.NewEncoder(conn).Encode(map[string]any{"id": req.ID, "result": map[string]any{"agents": []map[string]any{
					{"agent": "claude", "agent_status": "idle", "pane_id": "b1-pane", "workspace_id": "fixture", "tab_id": "fixture",
						"agent_session": map[string]string{"kind": "id", "value": "b1-native"}},
				}}})
			}
			_ = conn.Close()
		}
	}()
	t.Cleanup(func() { _ = listener.Close(); <-done })
	dir := cutDir(t, b7Seed+fmt.Sprintf(b1Seed, relay.HashChildToken("b1-token"), db.IsoIn(900)))
	upstream := newCutRust(t)
	t.Setenv(deps.ReadRoutesEnv, "")
	return cutHandler(t, dir, upstream.URL+prefix, webEmbedded), upstream
}

func q24FormalRequest(h http.Handler, target string, proof map[string]string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(http.MethodGet, target, nil)
	r.Host, r.RemoteAddr = "127.0.0.1", "127.0.0.1:5555"
	for key, value := range proof {
		r.Header.Set(key, value)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

func q24FormalRoleRejection(t *testing.T, h http.Handler, upstream *cutRust, target string) {
	t.Helper()
	w := q24FormalRequest(h, target, b1Proof())
	var body struct {
		Reason string `json:"reason"`
		BotID  string `json:"bot_id"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil || w.Code != http.StatusForbidden ||
		body.Reason != "role_required" || body.BotID != "b1-kid" || len(upstream.took()) != 0 {
		t.Fatalf("formal request returned %d %s", w.Code, w.Body.String())
	}
}

func TestQ24FormalChildAuthenticator(t *testing.T) {
	h, upstream := q24Formal(t, "")
	q24FormalRoleRejection(t, h, upstream, "/api/supervisor/state")
	w := q24FormalRequest(h, "/api/supervisor/state", b1Proof("X-AM-Child-Token", "fake-invalid"))
	if w.Code != http.StatusUnauthorized || len(upstream.took()) != 0 {
		t.Fatalf("invalid proof returned %d", w.Code)
	}
	w = q24FormalRequest(h, "/api/bots/b1-kid/messages", b1Proof())
	if got := upstream.took(); w.Code != http.StatusTeapot || len(got) != 1 || got[0] != "GET /api/bots/b1-kid/messages" {
		t.Fatalf("explicitly forwarded route returned %d", w.Code)
	}
}

func TestQ24FormalProxyTrailingSlash(t *testing.T) {
	h, upstream := q24Formal(t, "")
	q24FormalRoleRejection(t, h, upstream, "/api/supervisor/state/")
}

func TestQ24FormalProxyEncodedSlash(t *testing.T) {
	h, upstream := q24Formal(t, "")
	q24FormalRoleRejection(t, h, upstream, "/api/supervisor%2Fstate")
}

func TestQ24FormalProxyTargetPrefix(t *testing.T) {
	h, upstream := q24Formal(t, "/api/supervisor")
	q24FormalRoleRejection(t, h, upstream, "/state")
}

func TestQ24FormalProxyUnlistedRoute(t *testing.T) {
	h, upstream := q24Formal(t, "")
	w := q24FormalRequest(h, "/api/fixture-unlisted", b1Proof())
	if w.Code != http.StatusForbidden || !strings.Contains(w.Body.String(), "child_scope_denied") || len(upstream.took()) != 0 {
		t.Fatalf("unlisted route returned %d", w.Code)
	}
}
