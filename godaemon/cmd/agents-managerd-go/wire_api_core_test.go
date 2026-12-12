package main

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	apicore "github.com/Eden-Sun/agents-manager/godaemon/internal/api/core"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/auth"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/hookinbox"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/projecthooks"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/projectrelocate"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/routes"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/stateview"
)

func TestTheAPICoreRuntimeUsesTheRealViewsRelocatorAndProjectHooks(t *testing.T) {
	c := shadowCore(t, nil)
	rt := c.api.runtime
	if rt.Store != c.store || rt.Locks != c.rt.BotLock {
		t.Fatal("the API core shares the core store and bot locks")
	}
	if in, ok := rt.Inbox.(hookinbox.Inbox); !ok || in.DB != c.store {
		t.Fatalf("hook inbox %T", rt.Inbox)
	}
	v, ok := rt.Views.(stateview.Views)
	if !ok || v.Store != c.store {
		t.Fatalf("views %T", rt.Views)
	}
	r, ok := rt.Relocator.(projectrelocate.Relocator)
	if !ok || r.Store != c.store || r.Locks != c.rt.BotLock || r.LocalHome == nil {
		t.Fatalf("relocator %T %+v", rt.Relocator, r)
	}
	if home, err := os.UserHomeDir(); err != nil || home == "" || r.LocalHome() != home {
		t.Fatalf("relocator home %q, want the user's home %q (%v)", r.LocalHome(), home, err)
	}
	if rt.Config == nil || rt.Hosts == nil {
		t.Fatalf("config writer and host prober must be wired: %T %T", rt.Config, rt.Hosts)
	}
	if h, ok := rt.Projects.(projecthooks.Hooks); !ok || h.Store != c.store {
		t.Fatalf("project hooks %T", rt.Projects)
	}
	deps.Configure(deps.Deps{DB: c.conn, UIToken: auth.Fixed(coreRouteToken), Upstream: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/healthz" {
			w.WriteHeader(http.StatusOK)
			return
		}
		http.NotFound(w, r)
	})})
	t.Cleanup(deps.Reset)
	t.Setenv(deps.P2GroupsEnv, "core")
	handler := routes.Handler(http.NotFoundHandler())
	call := func(method, path, body string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, "http://127.0.0.1"+path, strings.NewReader(body))
		r.Header.Set("X-AM-Token", coreRouteToken)
		r.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		return w
	}
	if w := call(http.MethodGet, "/api/state", ""); w.Code != http.StatusOK {
		t.Fatalf("wired state: %d %s", w.Code, w.Body)
	}
	t.Cleanup(func() { _ = apicore.Configure(rt) })
	missing := rt
	missing.Config = nil
	if err := apicore.Configure(missing); err != nil {
		t.Fatal(err)
	}
	if w := call(http.MethodPost, "/api/projects", `{"path":"/tmp"}`); w.Code != http.StatusServiceUnavailable || !strings.Contains(w.Body.String(), `"what":"projects"`) {
		t.Fatalf("missing config: %d %s", w.Code, w.Body)
	}
	missing = rt
	missing.Hosts = nil
	if err := apicore.Configure(missing); err != nil {
		t.Fatal(err)
	}
	if w := call(http.MethodPost, "/api/projects", `{"path":"/tmp","host":"remote"}`); w.Code != http.StatusServiceUnavailable || !strings.Contains(w.Body.String(), `"what":"hosts"`) {
		t.Fatalf("missing hosts: %d %s", w.Code, w.Body)
	}
}

func wantPortUnavailable(t *testing.T, name string, err error, what string) {
	t.Helper()
	var lc *ports.LcError
	if !errors.As(err, &lc) || lc.Kind != ports.LcUnavailable || lc.Body["reason"] != "not_wired" || lc.Body["what"] != what ||
		lc.Body["error"] != "unavailable" || lc.Body["retryable"] != false {
		t.Fatalf("%s: want %s not_wired, got %#v", name, what, err)
	}
}

func TestEveryUnwiredAPIPortRefusesWithUnavailable(t *testing.T) {
	ctx := context.Background()
	s := apiStateSources{shadowCore(t, nil)}
	if _, err := s.Config(ctx); err != nil {
		t.Fatalf("wired Config: %v", err)
	}
	github := s.c.api.state.GitHub
	t.Cleanup(func() { s.c.api.state.GitHub = github })
	s.c.api.state.GitHub = nil
	sources := stateSourcesWhat(s)
	for name, c := range map[string]struct {
		err  error
		what string
	}{
		"Sources.Config":   {func() error { _, err := s.Config(ctx); return err }(), sources},
		"Sources.RunValue": {func() error { _, err := s.RunValue(ctx, dbBot(), nil, nil); return err }(), sources},
		"Sources.Top":      {func() error { _, err := s.Top(ctx); return err }(), sources},
	} {
		wantPortUnavailable(t, name, c.err, c.what)
	}
	if s.Connected() || s.BotConnected(ctx, dbBot(), "local") || s.LaunchStale(dbBot(), dbRun()) || s.Deferred("b") || s.LocalShimStale("b", false) {
		t.Fatal("unwired state sources never claim a connection, staleness or a deferral")
	}
	if rev, known := s.PolicyRevNow(dbBot(), nil, false); !known || rev == "" {
		t.Fatal("the policy revision needs no wiring and is always known")
	}
}

func stateSourcesWhat(s apiStateSources) string {
	var names []string
	for _, g := range s.missing() {
		names = append(names, g.source)
	}
	return "stateview.Sources: " + strings.Join(names, ", ")
}

func TestTheStateViewRefusesUntilItsSourcesAreWired(t *testing.T) {
	c := shadowCore(t, nil)
	ctx := context.Background()
	if _, err := c.api.runtime.Views.StateJSON(ctx); err != nil {
		t.Fatalf("wired StateJSON: %v", err)
	}
	github := c.api.state.GitHub
	t.Cleanup(func() { c.api.state.GitHub = github })
	c.api.state.GitHub = nil
	_, err := c.api.runtime.Views.StateJSON(ctx)
	wantPortUnavailable(t, "StateJSON", err, stateSourcesWhat(apiStateSources{c}))
	if _, err = c.api.runtime.Views.HostBaseline(ctx); err != nil {
		t.Fatalf("HostBaseline reads the wired settings: %v", err)
	}
}

func TestAPICoreEventsReachTheSharedBus(t *testing.T) {
	c := shadowCore(t, nil)
	before := c.bus.CurrentSeq()
	c.api.runtime.Emit("bot_changed", map[string]any{"bot_id": "b1"})
	events, ok := c.bus.Backlog(before)
	if !ok || len(events) != 1 || events[0].Kind != "bot_changed" || !strings.Contains(string(events[0].Data()), `"b1"`) {
		t.Fatalf("events %v ok=%v", events, ok)
	}
}

func dbBot() db.Bot { return db.Bot{ID: "b", Kind: "claude"} }
func dbRun() db.Run { return db.Run{ID: "r", BotID: "b", State: "running"} }

type configuredStateSources struct{ apiStateSources }

func (configuredStateSources) Config(context.Context) (stateview.Config, error) {
	return stateview.Config{}, nil
}

func TestTheStateViewPastAWiredConfigStillRefusesInsteadOfPanicking(t *testing.T) {
	c := shadowCore(t, nil)
	v := stateview.Views{Builder: stateview.Builder{Store: c.store, Sources: configuredStateSources{apiStateSources{c}}}, Baseline: apiStateSources{c}}
	if _, err := v.StateJSON(context.Background()); err != nil {
		t.Fatalf("wired StateJSON past Config: %v", err)
	}
	github := c.api.state.GitHub
	t.Cleanup(func() { c.api.state.GitHub = github })
	c.api.state.GitHub = nil
	defer func() {
		if r := recover(); r != nil {
			t.Fatalf("an unwired state source panicked once Config succeeded: %v", r)
		}
	}()
	_, err := v.StateJSON(context.Background())
	wantPortUnavailable(t, "StateJSON past Config", err, stateSourcesWhat(apiStateSources{c}))
}
