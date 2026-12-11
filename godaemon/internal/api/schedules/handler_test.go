package schedules

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/auth"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/routes"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/schedules"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/schedules/schedulestest"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/testdb"
)

const handlerToken = "ui-schedules-token"

type upstreamSpy struct{ hits int }

func (u *upstreamSpy) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path == "/api/healthz" {
		_, _ = w.Write([]byte(`{"ok":true}`))
		return
	}
	u.hits++
	w.WriteHeader(http.StatusTeapot)
}

func configureHandlers(t *testing.T) *upstreamSpy {
	t.Helper()
	useShadowStore(t)
	t.Setenv(deps.P2GroupsEnv, group)
	dir, ro := testdb.Fresh(t, "")
	up := &upstreamSpy{}
	deps.Configure(deps.Deps{DB: ro, DataDir: dir, UIToken: auth.Fixed(handlerToken), Upstream: up})
	t.Cleanup(deps.Reset)
	return up
}

func send(method, path, body string, headers ...string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, path, strings.NewReader(body))
	r.Header.Set("Content-Type", "application/json")
	for i := 0; i+1 < len(headers); i += 2 {
		r.Header.Set(headers[i], headers[i+1])
	}
	w := httptest.NewRecorder()
	routes.Handler(http.NotFoundHandler()).ServeHTTP(w, r)
	return w
}

func TestScheduleWritesAreUserOnly(t *testing.T) {
	up := configureHandlers(t)
	for _, c := range []struct{ method, path string }{
		{http.MethodPost, "/api/projects/p1/schedules"},
		{http.MethodPatch, "/api/schedules/s1"},
		{http.MethodDelete, "/api/schedules/s1"},
		{http.MethodPost, "/api/schedules/s1/run"},
	} {
		w := send(c.method, c.path, `{}`, "X-AM-Bot-Id", "b1", "X-AM-Bot-Token", "bot-token")
		if w.Code != http.StatusUnauthorized && w.Code != http.StatusForbidden {
			t.Fatalf("%s %s by a bot = %d %s, want 401/403", c.method, c.path, w.Code, w.Body)
		}
	}
	if up.hits != 0 {
		t.Fatalf("bot writes reached the Rust upstream %d times", up.hits)
	}
}

func TestUserWriteReachesTheHandlerAndRejectsBadBodies(t *testing.T) {
	configureHandlers(t)
	user := []string{"X-AM-Token", handlerToken}
	cases := []struct {
		name, body string
		status     int
	}{
		{"not json", `{"name":`, http.StatusBadRequest},
		{"missing name", `{"client_request_id":"c1","prompt":"p","bot_id":"b1","tz":"UTC","spec":{"mode":"daily","time":"09:00"}}`, http.StatusUnprocessableEntity},
		{"missing spec.mode", `{"client_request_id":"c1","name":"n","prompt":"p","bot_id":"b1","tz":"UTC","spec":{"time":"09:00"}}`, http.StatusUnprocessableEntity},
		{"wrong type", `{"client_request_id":"c1","name":"n","prompt":"p","bot_id":"b1","tz":"UTC","spec":{"mode":"daily","time":"09:00"},"retry_count":"two"}`, http.StatusUnprocessableEntity},
	}
	for _, c := range cases {
		w := send(http.MethodPost, "/api/projects/p1/schedules", c.body, user...)
		if w.Code != c.status {
			t.Fatalf("%s = %d %s, want %d", c.name, w.Code, w.Body, c.status)
		}
	}
}

func TestRebindRequiresScheduleIDsAndBotID(t *testing.T) {
	configureHandlers(t)
	w := send(http.MethodPost, "/api/projects/p1/schedules/rebind", `{"bot_id":"b2"}`, "X-AM-Token", handlerToken)
	if w.Code != http.StatusUnprocessableEntity {
		t.Fatalf("rebind without schedule_ids = %d %s", w.Code, w.Body)
	}
}

func TestBodyReaderLimitsAndDecodesOnce(t *testing.T) {
	r := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(`{"schedule_ids":["a"],"bot_id":"b"}`))
	raw, e := readBody(r)
	if e != nil {
		t.Fatal(e)
	}
	if got, _ := io.ReadAll(r.Body); len(got) != 0 {
		t.Fatal("body should be consumed once by readBody")
	}
	if e := requireFields(raw, "schedule_ids", "bot_id"); e != nil {
		t.Fatal(e.Status)
	}
	if e := requireFields(raw, "missing"); e == nil || e.Status != http.StatusUnprocessableEntity {
		t.Fatal("missing field must be 422")
	}
}

func useShadowStore(t *testing.T) {
	t.Helper()
	store, _ := testdb.ShadowStore(t, "")
	d, _ := schedulestest.Deps(context.Background())
	host, err := schedules.NewLiveHost(d)
	if err != nil {
		t.Fatal(err)
	}
	Configure(store, schedules.NewRunner(store, host), host)
	t.Cleanup(Reset)
}

func TestAnEnabledGroupStillGoesToRustUntilALiveHostIsConfigured(t *testing.T) {
	t.Setenv(deps.P2GroupsEnv, group)
	dir, ro := testdb.Fresh(t, "")
	up := &upstreamSpy{}
	deps.Configure(deps.Deps{DB: ro, DataDir: dir, UIToken: auth.Fixed(handlerToken), Upstream: up})
	t.Cleanup(deps.Reset)
	Reset()
	w := send(http.MethodPost, "/api/projects/p1/schedules", `{}`, "X-AM-Token", handlerToken)
	if w.Code != http.StatusTeapot || up.hits != 1 {
		t.Fatalf("without a live host the write must be proxied to Rust, got %d hits=%d", w.Code, up.hits)
	}
	if ConfiguredHost() != nil {
		t.Fatal("no host should be configured")
	}
	Configure(nil, nil, nil)
	if ConfiguredHost() != nil {
		t.Fatal("a partial Configure must leave the group closed")
	}
}

func TestConfiguredHostIsTheLiveHost(t *testing.T) {
	useShadowStore(t)
	if _, ok := ConfiguredHost().(*schedules.LiveHost); !ok {
		t.Fatalf("configured host is %T", ConfiguredHost())
	}
}

func TestConfigureWithAnyPartMissingClosesTheGroup(t *testing.T) {
	store, _ := testdb.ShadowStore(t, "")
	d, _ := schedulestest.Deps(context.Background())
	host, err := schedules.NewLiveHost(d)
	if err != nil {
		t.Fatal(err)
	}
	runner := schedules.NewRunner(store, host)
	t.Cleanup(Reset)
	for name, configure := range map[string]func(){
		"store":  func() { Configure(nil, runner, host) },
		"runner": func() { Configure(store, nil, host) },
		"host":   func() { Configure(store, runner, nil) },
	} {
		Configure(store, runner, host)
		if ConfiguredHost() == nil {
			t.Fatal("a complete Configure opens the group")
		}
		configure()
		if ConfiguredHost() != nil {
			t.Fatalf("Configure without %s must close the group", name)
		}
	}
}
