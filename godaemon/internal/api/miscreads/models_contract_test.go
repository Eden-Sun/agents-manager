package miscreads

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/auth"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/routes"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/runners/runaux"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/testdb"
)

type modelsContractFake struct {
	cache  map[string]map[string]any
	calls  int
	misses int
}

func (f *modelsContractFake) Get(key string) (map[string]any, bool) {
	v, ok := f.cache[key]
	return v, ok
}
func (f *modelsContractFake) List(_ context.Context, host, kind string, _ *string, refresh bool) (map[string]any, error) {
	f.calls++
	return map[string]any{"host": host, "kind": kind, "refresh": refresh}, nil
}
func (f *modelsContractFake) OnCacheMiss(_ context.Context, _, _ string, _ *string) map[string]any {
	f.misses++
	return map[string]any{"state": "scheduled"}
}
func (f *modelsContractFake) KindDisabled(context.Context, string, string) bool { return false }

func modelsContractFixture(t *testing.T) (fx, *modelsContractFake) {
	t.Helper()
	_, db := testdb.Fresh(t, seed+`
INSERT INTO bots(id,project_id,name,kind,hook_token,created_at) VALUES('agm','p1','agm','claude','agm-token','t'); INSERT INTO supervisors(id,bot_id,project_id,created_at,updated_at) VALUES('AGM','agm','p1','t','t');`)
	t.Setenv(deps.P2GroupsEnv, group)
	deps.Configure(deps.Deps{DB: db, UIToken: auth.Fixed(uiToken), Standalone: true, Upstream: http.NotFoundHandler()})
	t.Cleanup(deps.Reset)
	var forwarded []string
	f := fx{t: t, handler: routes.Handler(http.NotFoundHandler()), forwarded: &forwarded}
	fake := &modelsContractFake{cache: map[string]map[string]any{}}
	current.Store(&Runtime{Known: func(_ context.Context, host string) bool { return host == "local" || host == "remote" }, Models: &Models{Cache: fake, Lister: fake, Refresher: fake, Prefs: fake, BotHost: func(context.Context, string) (string, error) { return "remote", nil }, HasRole: func(_ context.Context, id string) (bool, error) { return id == "agm", nil }}})
	t.Cleanup(Reset)
	return f, fake
}

func TestModelCacheMissReturnsRetryWithoutForegroundCLI(t *testing.T) {
	f, fake := modelsContractFixture(t)
	r := httptest.NewRequest(http.MethodGet, "/api/models?kind=codex", nil)
	r.Header.Set("X-AM-Bot-Id", "b1")
	r.Header.Set("X-AM-Bot-Token", "tok1")
	w := httptest.NewRecorder()
	f.handler.ServeHTTP(w, r)
	if w.Code != 503 || w.Header().Get("Retry-After") != "30" || !strings.Contains(w.Body.String(), `"error":"model_cache_miss"`) || fake.calls != 0 || fake.misses != 1 {
		t.Fatalf("status=%d header=%q body=%s calls=%d misses=%d", w.Code, w.Header().Get("Retry-After"), w.Body.String(), fake.calls, fake.misses)
	}
}

func TestModelRefreshUserAndAGMCallListerOnce(t *testing.T) {
	f, fake := modelsContractFixture(t)
	for _, headers := range [][]string{asUser, {"X-AM-Bot-Id", "agm", "X-AM-Bot-Token", "agm-token"}} {
		code, body := f.get("/api/models?kind=codex&refresh=1", headers)
		if code != 200 || !strings.Contains(body, `"refresh":true`) {
			t.Fatalf("status=%d body=%s", code, body)
		}
	}
	if fake.calls != 2 || fake.misses != 0 {
		t.Fatalf("calls=%d misses=%d", fake.calls, fake.misses)
	}
}

func TestRemoteBotModelsUseRequestedHostCache(t *testing.T) {
	f, fake := modelsContractFixture(t)
	for _, host := range []string{"local", "remote"} {
		fake.cache[runaux.CacheKey(host, "codex", nil)] = map[string]any{"host": host}
	}
	for _, tc := range []struct{ query, host string }{{"&self_host=1", "remote"}, {"&self_host=1&host=local", "local"}, {"", "local"}} {
		code, body := f.get("/api/models?kind=codex"+tc.query, asBot)
		if code != 200 || !strings.Contains(body, `"host":"`+tc.host+`"`) {
			t.Errorf("%s status=%d body=%s", tc.query, code, body)
		}
	}
	if fake.calls != 0 || fake.misses != 0 {
		t.Fatalf("calls=%d misses=%d", fake.calls, fake.misses)
	}
}
