package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/auth"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/routes"
)

func w7Handler(t *testing.T, c *core) http.Handler {
	t.Helper()
	deps.Configure(deps.Deps{DB: c.conn, UIToken: auth.Fixed(coreRouteToken), Upstream: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/healthz" {
			w.WriteHeader(http.StatusOK)
			return
		}
		t.Errorf("unexpected upstream call: %s %s", r.Method, r.URL.Path)
		w.WriteHeader(http.StatusTeapot)
	})})
	t.Cleanup(deps.Reset)
	t.Setenv(deps.P2GroupsEnv, "core")
	return routes.Handler(http.NotFoundHandler())
}

func w7Call(h http.Handler, method, path, body string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, "http://127.0.0.1"+path, strings.NewReader(body))
	r.Header.Set("X-AM-Token", coreRouteToken)
	r.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

func w7JSON(t *testing.T, w *httptest.ResponseRecorder, code int) map[string]any {
	t.Helper()
	var got map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &got); w.Code != code || err != nil {
		t.Fatalf("want HTTP %d JSON, got %d %s (%v)", code, w.Code, w.Body, err)
	}
	return got
}

func w7Without[T any](slot *T) func() func() {
	return func() func() {
		old := *slot
		var zero T
		*slot = zero
		return func() { *slot = old }
	}
}

func TestTheWiredStateRouteRefusesEachMissingSourceForUserAndBot(t *testing.T) {
	e := b1Core(t)
	c, p := e.c, e.c.lcRun.peers
	principals := map[string]map[string]string{
		"user": {"X-AM-Token": bp1UIToken},
		"bot":  {"X-AM-Bot-Id": "b7-b", "X-AM-Bot-Token": "b7-token"},
	}
	for name, headers := range principals {
		t.Run("complete_"+name, func(t *testing.T) {
			body := w7JSON(t, e.as(headers, http.MethodGet, "/api/state"), http.StatusOK)
			if projects, ok := body["projects"].([]any); !ok || len(projects) == 0 {
				t.Fatalf("state lost seeded projects: %#v", body["projects"])
			}
		})
	}
	for _, tc := range []struct {
		source  string
		without func() func()
	}{
		{"config", w7Without(&c.hosts.cfg)},
		{"hosts", w7Without(&c.api.state.Hosts)},
		{"restart_batch", w7Without(&c.api.state.RestartBatch)},
		{"cli_updates", w7Without(&c.api.state.CLIUpdates)},
		{"update_chains", w7Without(&c.api.state.UpdateChains)},
		{"default_connected", w7Without(&c.events.runtime)},
		{"limit_hit", w7Without(&c.run.quotaStore)},
		{"run.background_jobs", w7Without(&c.lcRun.counts)},
		{"run.cache", w7Without(&c.lcTurn.ledger)},
		{"run.composer_warning", w7Without(&p.ComposerWarning)},
		{"run.agy_waiting", w7Without(&p.AgyWaiting)},
		{"run.hook_details", w7Without(&p.HookDetails)},
		{"run.blocked_reason", w7Without(&p.BlockedReason)},
		{"run.prompt_suggestion", w7Without(&p.PromptSuggestion)},
		{"run.compacting_since", w7Without(&p.Compacting)},
		{"run.turn_error_kind", w7Without(&p.TurnErrorKind)},
		{"github", w7Without(&c.api.state.GitHub)},
		{"codex_reset", w7Without(&c.api.state.CodexReset)},
		{"herdr_updates", w7Without(&c.api.state.HerdrUpdates)},
		{"deploy_wait", w7Without(&c.api.state.DeployWait)},
	} {
		t.Run(tc.source, func(t *testing.T) {
			defer tc.without()()
			for name, headers := range principals {
				t.Run(name, func(t *testing.T) {
					defer func() {
						if r := recover(); r != nil {
							t.Fatalf("missing %s panicked: %v", tc.source, r)
						}
					}()
					got := w7JSON(t, e.as(headers, http.MethodGet, "/api/state"), http.StatusServiceUnavailable)
					if got["reason"] != "not_wired" {
						t.Fatalf("missing %s did not refuse as not_wired: %v", tc.source, got)
					}
					switch tc.source {
					case "config", "hosts", "restart_batch", "cli_updates", "update_chains", "github":
						if got["what"] != tc.source {
							t.Fatalf("missing %s: want what=%q, got %v", tc.source, tc.source, got)
						}
					}
				})
			}
		})
	}
	if len(e.upstream) != 0 {
		t.Fatalf("state route was forwarded: %v", e.upstream)
	}
}
