package main

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"runtime"
	"strconv"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/auth"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/routes"
)

type liveFakeProbe struct {
	cmds, listen, cwds string
}

func (p *liveFakeProbe) PortMode() ports.Mode                { return ports.ModeLive }
func (p *liveFakeProbe) Dump(context.Context) (string, bool) { return "", true }
func (p *liveFakeProbe) Listen(context.Context, []int32) (string, bool) {
	return p.listen, true
}
func (p *liveFakeProbe) Cwds(context.Context, []int32) (string, bool) {
	return p.cwds, true
}
func (p *liveFakeProbe) Commands(context.Context) (string, bool) { return p.cmds, true }

func TestLivePreviewUsesConfiguredManagementSession(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("preview answers unsupported_on_windows on Windows (WP7a)")
	}
	c := liveProjectsCore(t, "[server]\nlisten = '127.0.0.1:9'\nherdr_session = \"custom-iso\"\n")
	if got := c.preview.envs.Management; got != "custom-iso" {
		t.Fatalf("preview.envs.Management = %q, want %q", got, "custom-iso")
	}

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("preview-ok"))
	})}
	go func() { _ = srv.Serve(ln) }()
	defer srv.Close()
	_, portStr, _ := net.SplitHostPort(ln.Addr().String())
	portNum, _ := strconv.Atoi(portStr)

	dir := t.TempDir()
	c.preview.sources.probe = &liveFakeProbe{
		cmds:   "  77 node " + dir + "/node_modules/.bin/vite\n",
		listen: "p77\nn127.0.0.1:" + portStr + "\n",
		cwds:   "p77\nn" + dir + "\n",
	}
	wireExec(t, c, "INSERT INTO projects (id, path, label, host, created_at) VALUES ('p1',?,'p','local','t')", dir)
	wireExec(t, c, "INSERT INTO bots (id, project_id, name, kind, cwd, hook_token, created_at) VALUES ('b1','p1','b1','claude',?,'tok','t')", dir)
	deps.Configure(deps.Deps{
		DB:         c.conn,
		UIToken:    auth.Fixed("prev-tok"),
		Standalone: true,
		Upstream:   http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusTeapot) }),
	})
	t.Cleanup(deps.Reset)
	t.Setenv(deps.P2GroupsEnv, "preview")
	h := routes.Handler(http.NotFoundHandler())

	do := func(method, path, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, "http://127.0.0.1"+path, strings.NewReader(body))
		req.Header.Set("X-AM-Token", "prev-tok")
		if body != "" {
			req.Header.Set("Content-Type", "application/json")
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		return w
	}

	wStart := do(http.MethodPost, "/api/bots/b1/preview", `{"mode":"attach","port":`+strconv.Itoa(portNum)+`}`)
	if wStart.Code != http.StatusOK {
		t.Fatalf("POST preview = %d %s", wStart.Code, wStart.Body)
	}
	wGet := do(http.MethodGet, "/api/bots/b1/preview", "")
	if wGet.Code != http.StatusOK {
		t.Fatalf("GET preview = %d %s", wGet.Code, wGet.Body)
	}
	var got struct {
		Status string `json:"status"`
		Port   uint16 `json:"port"`
	}
	if err := json.Unmarshal(wGet.Body.Bytes(), &got); err != nil || got.Port != uint16(portNum) {
		t.Fatalf("GET preview body = %s, err = %v", wGet.Body, err)
	}
	wTicket := do(http.MethodPost, "/api/bots/b1/preview/ticket", "")
	if wTicket.Code != http.StatusConflict {
		t.Fatalf("POST local preview ticket = %d %s, want 409", wTicket.Code, wTicket.Body)
	}
	wStop := do(http.MethodDelete, "/api/bots/b1/preview", "")
	if wStop.Code != http.StatusOK {
		t.Fatalf("DELETE preview = %d %s", wStop.Code, wStop.Body)
	}
	wAfter := do(http.MethodGet, "/api/bots/b1/preview", "")
	if wAfter.Code != http.StatusOK || !strings.Contains(wAfter.Body.String(), `"status":"off"`) {
		t.Fatalf("GET preview after stop = %d %s", wAfter.Code, wAfter.Body)
	}
}
