package main

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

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
	for _, c := range []struct{ method, path, body, what string }{
		{http.MethodGet, "/api/state", "", stateSourcesWhat(apiStateSources{c0})},
		{http.MethodPost, "/api/bots/b1/stop", "{}", "lcRun.peers.Messages"},
		{http.MethodPost, "/api/bots/b1/recheck-status", "", "Rechecker"},
		{http.MethodPost, "/api/turns/t1/abandon", "", "lcRun.peers.Messages"},
		{http.MethodPost, "/api/bots/b1/keep-warm/skip", `{"skip":true}`, "events.project"},
		{http.MethodPost, "/api/projects", `{"path":` + jsonString(t, t.TempDir()) + `}`, "projects"},
		{http.MethodPost, "/api/projects", `{"path":"/srv/app","host":"m4p"}`, "projects"},
	} {
		forwarded = nil
		r := httptest.NewRequest(c.method, "http://127.0.0.1"+c.path, strings.NewReader(c.body))
		r.Header.Set("X-AM-Token", coreRouteToken)
		r.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		if len(forwarded) != 0 {
			t.Errorf("%s %s with the core group on must be answered by Go, but went to Rust: %v", c.method, c.path, forwarded)
			continue
		}
		var body map[string]any
		_ = json.Unmarshal(w.Body.Bytes(), &body)
		if w.Code != http.StatusServiceUnavailable || body["error"] != "unavailable" || body["reason"] != "not_wired" ||
			body["what"] != c.what || body["retryable"] != false || w.Header().Get("Retry-After") == "" {
			t.Errorf("%s %s %s: want 503 not_wired for %s, got %d %s", c.method, c.path, c.body, c.what, w.Code, w.Body.String())
		}
	}
	for _, path := range []string{"/api/relay/resolve?target=bot:b1", "/api/relay-requests?from=b1"} {
		forwarded = nil
		r := httptest.NewRequest(http.MethodGet, "http://127.0.0.1"+path, nil)
		r.Header.Set("X-AM-Token", coreRouteToken)
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		want := "GET " + strings.SplitN(path, "?", 2)[0]
		if w.Code != http.StatusTeapot || len(forwarded) != 1 || forwarded[0] != want {
			t.Errorf("%s stays with Rust while its relay view ports are unwired, got %d %v", path, w.Code, forwarded)
		}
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
			if w.Code != http.StatusTeapot || len(forwarded) != 1 || forwarded[0] != "POST "+c.path {
				t.Errorf("%s with %s: relay routes stay with Rust while api.runtime.Relay is unassembled, got %d %v", c.path, name, w.Code, forwarded)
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
