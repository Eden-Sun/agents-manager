//go:build unix

package main

import (
	"database/sql"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/fstest"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/appstate"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/herdr"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/testdb"
)

const liveL2Seed = `
INSERT INTO projects (id,path,label,host,created_at) VALUES ('p1','/fake/project','alpha','local','2026-12-01T00:00:00.000Z');
INSERT INTO bots (id,project_id,name,kind,hook_token,managed_by,created_at) VALUES ('b1','p1','lead','claude','tok-b1','user','2026-12-01T00:00:00.000Z');
INSERT INTO conversations (id,bot_id,created_at) VALUES ('c1','b1','2026-12-01T00:00:00.000Z');
INSERT INTO runs (id,bot_id,state,agent_status,workspace_id,tab_id,pane_id,agent_name,herdr_session,host,native_session_id,started_at)
 VALUES ('r1','b1','running','working','w1','w1:t1','w1:p1','alpha-lead','agents-manager','local','s1','2026-12-01T00:00:00.000Z');
INSERT INTO turns (id,conversation_id,run_id,origin,status,delivery,native_session_id,created_at)
 VALUES ('t1','c1','r1','web','in_flight','ok','s1','2026-12-01T00:00:01.000Z');`

type liveL2Herdr struct {
	mu     sync.Mutex
	calls  []string
	agents []map[string]any
}

func (h *liveL2Herdr) result(method string) map[string]any {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.calls = append(h.calls, method)
	panes := []map[string]any{}
	for _, a := range h.agents {
		panes = append(panes, map[string]any{"pane_id": a["pane_id"], "workspace_id": "w1", "tab_id": a["tab_id"], "cwd": a["cwd"], "agent": a["agent"], "agent_status": a["agent_status"]})
	}
	switch method {
	case "ping":
		return map[string]any{"type": "pong", "version": "0.9.3", "protocol": 22}
	case "session.snapshot":
		return map[string]any{"snapshot": map[string]any{"workspaces": []any{map[string]any{"workspace_id": "w1", "label": "alpha"}}, "tabs": []any{}, "panes": panes, "agents": h.agents}}
	case "agent.list":
		return map[string]any{"agents": h.agents}
	case "pane.list":
		return map[string]any{"panes": panes}
	}
	return map[string]any{}
}

func (h *liveL2Herdr) count() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return len(h.calls)
}

func (h *liveL2Herdr) serve(t *testing.T, home, session string) {
	t.Helper()
	socket := herdr.SessionSocket(home, session)
	if err := os.MkdirAll(filepath.Dir(socket), 0o700); err != nil {
		t.Fatal(err)
	}
	listener, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			go func() {
				defer conn.Close()
				for dec, enc := json.NewDecoder(conn), json.NewEncoder(conn); ; {
					var call assemblyHerdrCall
					if dec.Decode(&call) != nil || enc.Encode(map[string]any{"id": call.ID, "result": h.result(call.Method)}) != nil {
						return
					}
				}
			}()
		}
	}()
}

func liveL2Core(t *testing.T, h *liveL2Herdr) (*core, http.Handler) {
	t.Helper()
	t.Cleanup(releaseRouteRuntimes)
	assemblyHome(t)
	home := os.Getenv("HOME")
	dir := defaultDataDir()
	t.Setenv("AM_DATA_DIR", dir)
	fresh, _ := testdb.Fresh(t, liveL2Seed)
	raw, err := os.ReadFile(db.Path(fresh))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	for path, data := range map[string][]byte{db.Path(dir): raw, config.PathIn(dir): []byte("[server]\nlisten='127.0.0.1:45678'\n"), filepath.Join(dir, "ui-token"): []byte("fake-ui")} {
		if err := os.WriteFile(path, data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	h.serve(t, home, "agents-manager")
	c, err := buildCoreForTest(t, options{live: true, dataDir: dir, mode: ports.ModeLive, serveAPI: true, port: 45678, exe: "/fake/agents-managerd-go", state: appstate.New("")})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.shutdown(nil) })
	if c.hosts.sessions.LocalSession != "agents-manager" {
		t.Fatalf("fixture session %q", c.hosts.sessions.LocalSession)
	}
	c.state.Startup.SetReady(true)
	return c, c.liveHandler(fstest.MapFS{})
}

func liveL2Post(t *testing.T, h http.Handler, path, contentType, body string, header map[string]string) (int, string) {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
	req.Host, req.RemoteAddr = "127.0.0.1:45678", "127.0.0.1:43210"
	req.Header.Set("Content-Type", contentType)
	for k, v := range header {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec.Code, rec.Body.String()
}

func liveL2Form(t *testing.T, h http.Handler, path string, form url.Values) (int, string) {
	t.Helper()
	form.Set("bot_id", "b1")
	return liveL2Post(t, h, path, "application/x-www-form-urlencoded", form.Encode(), map[string]string{"X-AM-Bot-Id": "b1", "X-AM-Bot-Token": "tok-b1"})
}

func liveL2Count(t *testing.T, conn *sql.DB, query string) int {
	t.Helper()
	var n int
	if err := conn.QueryRow(query).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func liveL2Step(t *testing.T, c *core, name string) step {
	t.Helper()
	i := slices.IndexFunc(c.recover, func(s step) bool { return s.name == name })
	if i < 0 {
		t.Fatalf("startup never runs %q", name)
	}
	return c.recover[i]
}
