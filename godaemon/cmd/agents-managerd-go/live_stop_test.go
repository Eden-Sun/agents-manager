package main

import (
	"bytes"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"
)

func TestLiveUserStopRefusalsAreVisible(t *testing.T) {
	opts := liveFixture(t)
	c, err := buildCoreForTest(t, opts)
	if err != nil {
		t.Fatal(err)
	}
	defer c.shutdown(nil)
	h := c.liveHandler(fstest.MapFS{})
	tok, err := os.ReadFile(filepath.Join(opts.dataDir, "ui-token"))
	if err != nil {
		t.Fatal(err)
	}
	var logs bytes.Buffer
	saved := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
	defer slog.SetDefault(saved)
	stop := func(token string, status int, reason string) {
		t.Helper()
		logs.Reset()
		r := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:45678/api/bots/remote/stop", nil)
		r.RemoteAddr = "127.0.0.1:45670"
		r.Header.Set("X-AM-Token", token)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != status {
			t.Fatalf("stop returned %d, want %d", w.Code, status)
		}
		line := logs.String()
		for _, want := range []string{"level=WARN", "bot stop refused", "bot=remote", "reason=" + reason} {
			if !strings.Contains(line, want) {
				t.Fatalf("missing %s in %s", want, line)
			}
		}
		if strings.Contains(line, token) {
			t.Fatal("logged authorization")
		}
	}
	user := strings.TrimSpace(string(tok))
	stop(user, 503, "starting")
	c.state.Startup.SetReady(true)
	stop("wrong-fixture", 401, "unauthorized")
	now := "2026-01-01T00:00:00Z"
	if _, err := c.conn.Exec("INSERT INTO projects(id,path,label,host,created_at) VALUES('p','/fixture','p','unconnected',?)", now); err != nil {
		t.Fatal(err)
	}
	if _, err := c.conn.Exec("INSERT INTO bots(id,project_id,name,kind,hook_token,created_at) VALUES('remote','p','remote','claude','fake-hook',?)", now); err != nil {
		t.Fatal(err)
	}
	stop(user, 204, "no_active_run")
	if _, err := c.conn.Exec("INSERT INTO runs(id,bot_id,state,agent_status,pane_id,herdr_session,started_at) VALUES('r','remote','running','idle','w1:p1','agents-manager',?)", now); err != nil {
		t.Fatal(err)
	}
	stop(user, 502, "no_herdr_session")
	if _, err := c.conn.Exec("UPDATE projects SET handed_off_to='other' WHERE id='p'"); err != nil {
		t.Fatal(err)
	}
	stop(user, 409, "handed_off")
	c.lcRun.peers.StopPreview = nil
	stop(user, 503, "not_wired")
}

func TestObserveLiveStopLogsTrailingSlashAndChunkedRefusals(t *testing.T) {
	var logs bytes.Buffer
	saved := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
	defer slog.SetDefault(saved)
	chunked := observeLiveStop(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusConflict)
		_, _ = w.Write([]byte(`{"reason":"handed_off","what":"pro`))
		_, _ = w.Write([]byte(`ject"}`))
	}))
	r := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:45678/api/bots/remote/stop/", nil)
	w := httptest.NewRecorder()
	chunked.ServeHTTP(w, r)
	if w.Code != http.StatusConflict {
		t.Fatalf("status %d, want %d", w.Code, http.StatusConflict)
	}
	line := logs.String()
	for _, want := range []string{"level=WARN", "bot stop refused", "bot=remote", "reason=handed_off", "what=project"} {
		if !strings.Contains(line, want) {
			t.Fatalf("missing %s in %s", want, line)
		}
	}
	logs.Reset()
	ok := observeLiveStop(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{}`))
	}))
	r = httptest.NewRequest(http.MethodPost, "http://127.0.0.1:45678/api/bots/remote/stop", nil)
	ok.ServeHTTP(httptest.NewRecorder(), r)
	if logs.Len() != 0 {
		t.Fatalf("successful stop logged %s", logs.String())
	}
}
