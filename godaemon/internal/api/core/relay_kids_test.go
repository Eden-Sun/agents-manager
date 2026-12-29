package core

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/cacheclock"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports/portstest"
)

type noKeepWarmWindows struct{}

func (noKeepWarmWindows) WindowOpen(string) bool { return false }
func (noKeepWarmWindows) EchoOpen(string) bool   { return false }
func (noKeepWarmWindows) RetainRuns([]string)    {}

func lines(at map[string]string) *cacheclock.Clock {
	c := cacheclock.New(noKeepWarmWindows{}, portstest.NewFakeClock(0))
	old, next := `{"cost":{"total_api_duration_ms":1}}`, `{"cost":{"total_api_duration_ms":2}}`
	for run, when := range at {
		c.OnStatusline(run, &old, &next, when)
	}
	return c
}

func (e *env) kidsExec(t *testing.T, stmt string, args ...any) {
	t.Helper()
	if err := e.store.Write(context.Background(), func(q db.CoreConn) error {
		_, err := q.ExecContext(context.Background(), stmt, args...)
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

func (e *env) kids(body, token string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(http.MethodPost, "/relay/kids", strings.NewReader(body))
	r.Host = "127.0.0.1"
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	if token != "" {
		r.Header.Set("X-AM-Bot-Token", token)
	}
	w := httptest.NewRecorder()
	e.h.ServeHTTP(w, r)
	return w
}

func TestRelayKidsListsOnlyTheCallersLiveChildren(t *testing.T) {
	e := newEnv(t)
	rt0 := *runtime.Load()
	rt0.Statuslines = lines(nil)
	runtime.Store(&rt0)
	w := e.kids("bot_id=b", "tok")
	if w.Code != http.StatusOK || w.Body.String() != "" || w.Header().Get("Content-Type") != "text/plain; charset=utf-8" {
		t.Fatalf("%d %q %q", w.Code, w.Body, w.Header().Get("Content-Type"))
	}
	e.kidsExec(t, `INSERT INTO bots (id, project_id, name, kind, hook_token, created_at, managed_by, parent_bot_id, deleted_at) VALUES
		('k1', 'p', 'k1', 'claude', 'x1', 't', 'child', 'b', NULL),
		('k2', 'p', 'k2', 'claude', 'x2', 't', 'child', 'b', NULL),
		('k3', 'p', 'k3', 'claude', 'x3', 't', 'child', 'cx', NULL),
		('k4', 'p', 'k4', 'claude', 'x4', 't', 'child', 'b', 't')`)
	e.kidsExec(t, "INSERT INTO runs (id, bot_id, state, agent_status, pane_id, agent_name, started_at) VALUES ('r1', 'k1', 'running', 'idle', 'p1', 'b-k1', 't')")
	at := time.Now().UTC().Add(-10 * time.Minute).Format("2006-01-02T15:04:05.000Z")
	rt := *runtime.Load()
	rt.Statuslines = lines(map[string]string{"r1": at})
	runtime.Store(&rt)
	text := e.kids("bot_id=b", "tok").Body.String()
	if !strings.Contains(text, "  b-k1  idle  cache 熱，還剩約 50 分\n") || !strings.Contains(text, "  k2  stopped  沒在跑\n") || strings.Contains(text, "k3") || strings.Contains(text, "k4") || strings.Contains(text, "  k1  ") {
		t.Fatal(text)
	}
	rt.Statuslines = lines(nil)
	runtime.Store(&rt)
	if text := e.kids("bot_id=b", "tok").Body.String(); !strings.Contains(text, "  b-k1  idle  cache 不明\n") {
		t.Fatal(text)
	}
}

func TestRelayKidsNeedsTheBotsOwnTokenAndRefusesRestrictedShares(t *testing.T) {
	e := newEnv(t)
	rt0 := *runtime.Load()
	rt0.Statuslines = lines(nil)
	runtime.Store(&rt0)
	e.kidsExec(t, "UPDATE shared_bots SET profile='restricted' WHERE bot_id='share'")
	e.kidsExec(t, "INSERT INTO bots (id, project_id, name, kind, hook_token, created_at, managed_by) VALUES ('blank', 'p', 'blank', 'claude', '', 't', 'user')")
	for _, c := range []struct {
		body, token string
		code        int
	}{
		{"bot_id=b", "", http.StatusUnauthorized},
		{"bot_id=blank", "", http.StatusUnauthorized},
		{"bot_id=b", "wrong", http.StatusUnauthorized},
		{"bot_id=b", "tok-cx", http.StatusUnauthorized},
		{"bot_id=nobody", "tok", http.StatusUnauthorized},
		{"bot_id=gone", "tok", http.StatusUnauthorized},
		{"bot_id=share", "h5", http.StatusForbidden},
		{"bot_id=b", "tok", http.StatusOK},
	} {
		if w := e.kids(c.body, c.token); w.Code != c.code || (c.code != http.StatusOK && w.Body.String() != "") {
			t.Fatalf("%s %s: %d %q", c.body, c.token, w.Code, w.Body)
		}
	}
}

func TestRelayKidsLeavesUnparsedBodiesUnhandled(t *testing.T) {
	e := newEnv(t)
	const unhandled = `{"error":"not_handled_in_go","method":"POST","path":"/relay/kids"}`
	if w := e.kids("other=1", "tok"); w.Code != http.StatusBadGateway || w.Body.String() != unhandled || len(e.up.Seen()) != 1 {
		t.Fatal(w.Code, w.Body, e.up.Seen())
	}
	w := e.do(http.MethodPost, "/relay/kids", `{"bot_id":"b"}`, []string{"X-AM-Bot-Token", "tok"})
	if w.Code != http.StatusBadGateway || w.Body.String() != unhandled || len(e.up.Seen()) != 2 {
		t.Fatal(w.Code, w.Body, e.up.Seen())
	}
}

func TestRelayKidsAnswers5xxWhenTheBotReadFails(t *testing.T) {
	e := newEnv(t)
	rt0 := *runtime.Load()
	rt0.Statuslines = lines(nil)
	runtime.Store(&rt0)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	r := httptest.NewRequest(http.MethodPost, "/relay/kids", strings.NewReader("bot_id=b"))
	r.Host = "127.0.0.1"
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	r.Header.Set("X-AM-Bot-Token", "tok")
	if w := e.serve(r.WithContext(ctx)); w.Code != http.StatusServiceUnavailable {
		t.Fatalf("%d", w.Code)
	}
}
