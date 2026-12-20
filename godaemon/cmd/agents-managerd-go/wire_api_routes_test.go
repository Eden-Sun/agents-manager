package main

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"runtime"
	"strings"
	"testing"

	apicore "github.com/Eden-Sun/agents-manager/godaemon/internal/api/core"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/auth"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/hookrecv"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports/portstest"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/routes"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/testdb"
)

const coreRouteToken = "ui-core-route-token"

func TestCoreRoutesAnswerNotWiredWhileTheirPortsAreMissing(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX absolute project paths (e.g. /tmp/...) are not absolute on Windows")
	}
	c0 := shadowCore(t, nil)
	_, ro := testdb.Fresh(t, "")
	var forwarded []string
	deps.Configure(deps.Deps{DB: ro, UIToken: auth.Fixed(coreRouteToken), Upstream: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/healthz" {
			w.WriteHeader(http.StatusOK)
			return
		}
		forwarded = append(forwarded, r.Method+" "+r.URL.Path)
		w.WriteHeader(http.StatusTeapot)
	})})
	t.Cleanup(deps.Reset)
	t.Setenv(deps.P2GroupsEnv, "core")
	handler := routes.Handler(http.NotFoundHandler())
	original := c0.api.runtime
	t.Cleanup(func() { _ = apicore.Configure(original) })
	for _, tc := range []struct {
		method, path, body, dep string
		wired                   int
	}{
		{http.MethodGet, "/api/state", "", "state", http.StatusOK},
		{http.MethodPost, "/api/bots/b1/stop", "{}", "messages", http.StatusNotFound},
		{http.MethodPost, "/api/turns/t1/abandon", "", "messages", http.StatusNotFound},
		{http.MethodPost, "/api/bots/b1/keep-warm/skip", `{"skip":true}`, "status", http.StatusNotFound},
		{http.MethodPost, "/api/projects", `{"path":` + jsonString(t, t.TempDir()) + `}`, "projects", http.StatusOK},
		{http.MethodPost, "/api/projects", `{"path":"/fake/app","host":"fake-remote"}`, "projects", http.StatusNotFound},
	} {
		do := func() *httptest.ResponseRecorder {
			forwarded = nil
			r := httptest.NewRequest(tc.method, "http://127.0.0.1"+tc.path, strings.NewReader(tc.body))
			r.Header.Set("X-AM-Token", coreRouteToken)
			r.Header.Set("Content-Type", "application/json")
			w := httptest.NewRecorder()
			handler.ServeHTTP(w, r)
			return w
		}
		if w := do(); w.Code != tc.wired || len(forwarded) != 0 {
			t.Errorf("wired %s %s: got %d %s forwarded=%v", tc.method, tc.path, w.Code, w.Body, forwarded)
		}
		var restore func()
		var what string
		switch tc.dep {
		case "state":
			old := c0.api.state.GitHub
			c0.api.state.GitHub = nil
			restore = func() { c0.api.state.GitHub = old }
			what = "github"
		case "messages":
			old := c0.lcRun.peers.Messages
			c0.lcRun.peers.Messages = nil
			restore = func() { c0.lcRun.peers.Messages = old }
			what = "lcRun.peers.Messages"
		case "status":
			old := c0.events.project
			c0.events.project = nil
			restore = func() { c0.events.project = old }
			what = "events.project"
		case "projects":
			rt := original
			rt.Config = nil
			if err := apicore.Configure(rt); err != nil {
				t.Fatal(err)
			}
			restore = func() { _ = apicore.Configure(original) }
			what = "projects"
		}
		w := do()
		restore()
		var body map[string]any
		_ = json.Unmarshal(w.Body.Bytes(), &body)
		if len(forwarded) != 0 || w.Code != http.StatusServiceUnavailable || body["error"] != "unavailable" || body["reason"] != "not_wired" || body["what"] != what || body["retryable"] != false || w.Header().Get("Retry-After") == "" {
			t.Errorf("unwired %s %s: want 503 for %s, got %d %s forwarded=%v", tc.method, tc.path, what, w.Code, w.Body.String(), forwarded)
		}
	}
	path := "/api/relay/resolve?target=bot:b1"
	doRelay := func() *httptest.ResponseRecorder {
		forwarded = nil
		r := httptest.NewRequest(http.MethodGet, "http://127.0.0.1"+path, nil)
		r.Header.Set("X-AM-Token", coreRouteToken)
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		return w
	}
	if w := doRelay(); w.Code != http.StatusBadRequest || len(forwarded) != 0 {
		t.Errorf("user cannot resolve as a bot: %d %v", w.Code, forwarded)
	}
	missing := original
	missing.Policy = nil
	if err := apicore.Configure(missing); err != nil {
		t.Fatal(err)
	}
	if w := doRelay(); w.Code != http.StatusTeapot || len(forwarded) != 1 || forwarded[0] != "GET /api/relay/resolve" {
		t.Errorf("missing relay policy must proxy: %d %v", w.Code, forwarded)
	}
	if err := apicore.Configure(original); err != nil {
		t.Fatal(err)
	}

	for _, c := range []struct{ path, form string }{
		{"/relay/spawn/begin", "bot_id=b1&purpose=agent&pane_id=w1-5&child_name=k&kind=claude"},
		{"/relay/spawn/finish", "bot_id=b1&permit_id=p1&pane_id=w1-5&purpose=agent"},
		{"/relay/spawn/abort", "bot_id=b1&permit_id=p1"},
		{"/relay/spawn/claim", "bot_id=b1&pane_id=w1-7"},
		{"/relay/announce", "bot_id=b1&to_agent=bot%3Ab2&delivery_id=d&text=hi"},
		{"/relay/pane", "bot_id=b1&pane_id=w1-9&purpose=x"},
	} {
		for name, creds := range map[string]map[string]string{
			"no credential": {},
			"ui token":      {"X-AM-Token": coreRouteToken},
			"bot proof":     {"X-AM-Bot-Id": "b1", "X-AM-Bot-Token": "tok1"},
		} {
			forwarded = nil
			r := httptest.NewRequest(http.MethodPost, "http://127.0.0.1"+c.path, strings.NewReader(c.form))
			r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			for k, v := range creds {
				r.Header.Set(k, v)
			}
			w := httptest.NewRecorder()
			handler.ServeHTTP(w, r)
			if strings.HasPrefix(c.path, "/relay/spawn/") && c.path != "/relay/spawn/claim" {
				if w.Code != http.StatusTeapot || len(forwarded) != 1 || forwarded[0] != "POST "+c.path {
					t.Errorf("%s with %s: unwired route must proxy, got %d %v", c.path, name, w.Code, forwarded)
				}
			} else if w.Code != http.StatusUnauthorized || len(forwarded) != 0 {
				t.Errorf("%s with %s: missing or invalid bot credential must be rejected, got %d %v", c.path, name, w.Code, forwarded)
			}
		}
	}
}

func jsonString(t *testing.T, s string) string {
	t.Helper()
	raw, err := json.Marshal(s)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

func TestTheHookSinkLooksUpTheEventsRuntimeAtCallTime(t *testing.T) {
	c := shadowCore(t, nil)
	sink, ok := c.api.runtime.Hooks.(apiHookSink)
	if !ok {
		t.Fatalf("hook sink %T", c.api.runtime.Hooks)
	}
	built := c.events.runtime
	t.Cleanup(func() { c.events.runtime = built })
	c.events.runtime = nil
	if got := sink.events(); got != nil {
		t.Fatalf("no events runtime yet must read as a nil submitter, got %#v", got)
	}
	later := &eventsRuntime{}
	c.events.runtime = later
	if got, ok := sink.events().(*eventsRuntime); !ok || got != later {
		t.Fatalf("a runtime built after wireAPI must be found when the hook arrives, got %#v", sink.events())
	}
}

type recordedStatusLines struct{ got []hookrecv.HookBody }

func (r *recordedStatusLines) SubmitStatusLine(b hookrecv.HookBody) { r.got = append(r.got, b) }

func TestAStatusLineIsHandedToTheEventsRuntime(t *testing.T) {
	rec := &recordedStatusLines{}
	apiHookSink{events: func() statusLineSubmitter { return rec }}.OfferStatusline(hookrecv.HookBody{BotID: "b1", Provider: "claude"})
	if len(rec.got) != 1 || rec.got[0].BotID != "b1" || rec.got[0].Provider != "claude" {
		t.Fatalf("submitted %+v", rec.got)
	}
}

func TestAStatusLineWithoutAnEventsRuntimeIsLoggedNotSilentlyDropped(t *testing.T) {
	var logged bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logged, nil)))
	t.Cleanup(func() { slog.SetDefault(prev) })
	apiHookSink{events: func() statusLineSubmitter { return nil }}.OfferStatusline(hookrecv.HookBody{BotID: "b1", Provider: "claude"})
	out := logged.String()
	if !strings.Contains(out, "level=WARN") || !strings.Contains(out, "statusline hook dropped") || !strings.Contains(out, "bot=b1") {
		t.Fatalf("want a warning naming the bot, got %q", out)
	}
}

func TestTheAPIAgentsReaderUsesTheCoreConfigReaderOnceItIsWired(t *testing.T) {
	c := shadowCore(t, nil)
	agents := c.api.runtime.Agents
	before := c.rt.ConfigReader
	t.Cleanup(func() { c.rt.ConfigReader = before })
	c.rt.ConfigReader = nil
	_, err := agents.AgentsFresh(context.Background())
	wantPortUnavailable(t, "AgentsFresh before W6", err, "ConfigReader")
	c.rt.ConfigReader = portstest.NewFakeConfigReader(ports.ConfigSnapshot{Agents: ports.AgentsConfig{UserTimeZone: "Asia/Taipei"}})
	got, err := agents.AgentsFresh(context.Background())
	if err != nil || got.UserTimeZone != "Asia/Taipei" {
		t.Fatalf("a config reader wired after wireAPI must be read when the prompt arrives: %+v %v", got, err)
	}
}
