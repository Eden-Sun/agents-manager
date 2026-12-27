package main

import (
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/auth"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
)

func liveRejectHandler(t *testing.T) http.Handler {
	t.Helper()
	opts := liveFixture(t)
	dir := opts.dataDir
	opts.dataDir = t.TempDir()
	if err := os.WriteFile(config.PathIn(opts.dataDir), []byte("[server]\ndata_dir='../"+filepath.Base(dir)+"'\nlisten='127.0.0.1:45679'\n"), 0600); err != nil {
		t.Fatal(err)
	}
	svc := filepath.Join(dir, auth.ServiceTokenPath("daemon-swap"))
	if err := os.MkdirAll(filepath.Dir(svc), 0700); err != nil {
		t.Fatal(err)
	}
	for path, value := range map[string]string{svc: "fake-service", filepath.Join(dir, "ui-token"): "fake-user"} {
		if err := os.WriteFile(path, []byte(value), 0600); err != nil {
			t.Fatal(err)
		}
	}
	c, err := buildCoreForTest(t, opts)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.shutdown(nil) })
	c.state.Startup.SetReady(true)
	return c.liveHandler(fstest.MapFS{})
}

func TestLiveMalformedBodiesGetRustRejections(t *testing.T) {
	h := liveRejectHandler(t)
	cases := []struct {
		method, path, body string
		code               int
	}{
		{http.MethodDelete, "/api/push/subscriptions", "", http.StatusBadRequest},
		{http.MethodPost, "/api/push/subscriptions", "{}", http.StatusUnprocessableEntity},
		{http.MethodPost, "/api/push/subscriptions", "{bad", http.StatusBadRequest},
		{http.MethodPost, "/api/push/presence", "[]", http.StatusUnprocessableEntity},
		{http.MethodPut, "/api/push/settings", "{bad", http.StatusBadRequest},
		{http.MethodPost, "/api/judge/collision-check", "{}", http.StatusUnprocessableEntity},
		{http.MethodPost, "/api/codex/stop-hook/trust", "null", http.StatusUnprocessableEntity},
		{http.MethodPost, "/api/pane-authorize", "{}", http.StatusUnprocessableEntity},
		{http.MethodPost, "/api/panes/fake/adopt", `{"owner_bot_id":1}`, http.StatusUnprocessableEntity},
		{http.MethodPut, "/api/panes/fake/alias", "{}", http.StatusUnprocessableEntity},
		{http.MethodPost, "/api/release-triage/verdicts", "{}", http.StatusUnprocessableEntity},
		{http.MethodPost, "/api/release-triage/publish", "{bad", http.StatusBadRequest},
		{http.MethodPost, "/api/quota/reset-credit/use", "{bad", http.StatusBadRequest},
	}
	for _, c := range cases {
		req := httptest.NewRequest(c.method, c.path, strings.NewReader(c.body))
		req.Host = "127.0.0.1:45678"
		req.RemoteAddr = "127.0.0.1:43210"
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-AM-Token", "fake-user")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		raw, _ := io.ReadAll(rec.Body)
		if rec.Code != c.code {
			t.Errorf("%s %s body=%q: got %d %q, want %d", c.method, c.path, c.body, rec.Code, raw, c.code)
		}
	}
}

func TestOldReadAloudClientsGetNotFound(t *testing.T) {
	h := liveRejectHandler(t)
	for method, path := range map[string]string{
		http.MethodPost: "/api/messages/old-message/speech",
		http.MethodGet:  "/api/voice-output/settings",
		http.MethodPut:  "/api/voice-output/settings",
	} {
		r := httptest.NewRequest(method, path, nil)
		r.Host = "127.0.0.1:45678"
		r.RemoteAddr = "127.0.0.1:43210"
		r.Header.Set("X-AM-Token", "fake-user")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != http.StatusNotFound {
			t.Errorf("%s %s: %d %s", method, path, w.Code, w.Body)
		}
	}
}
