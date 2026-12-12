package deps_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/auth"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/routes"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/testdb"
)

type standaloneChildAuth struct{}

func (standaloneChildAuth) ChildAuthWired() bool { return true }

func (standaloneChildAuth) AuthenticateChild(_ context.Context, spawnID, token string) (string, string, int) {
	if spawnID == "sp-sa" && token == "tok-sa" {
		return "bot-kid", "bot-parent", 0
	}
	return "", "", http.StatusUnauthorized
}

func init() {
	deps.RouteGroup("/api/supervisor/approvals", "sa-sup", deps.UserAndProxiedBot, served)
	deps.RouteGroup("/api/bots/{id}/messages", "sa-core", deps.UserAndBot, served)
	deps.RouteWrite(http.MethodPost, "/api/pane-authorize", "sa-panes", deps.UserAndBot, served)
	deps.RouteWrite(http.MethodPost, "/api/fs/dirs", "sa-misc", deps.UserAndProxiedBot, served)
	deps.RouteGroup("/api/quota", "sa-quota", deps.UserAndBot, served)
	deps.RouteGroup("/api/models", "sa-misc", deps.UserAndBot, served)
	deps.RouteGroup("/api/integration-updates", "sa-herdr", deps.UserAndBot, served)
	deps.RouteGroup("/api/upstream-updates", "sa-updates", deps.UserAndBot, served)
}

func TestStandaloneServesProxiedBotAndChildRoutesWithoutUpstream(t *testing.T) {
	_, ro := testdb.Fresh(t, `
INSERT INTO projects (id, path, label, created_at) VALUES ('pa', '/tmp/pa', 'A', '2026-01-01T00:00:00Z');
INSERT INTO bots (id, project_id, name, kind, hook_token, created_at) VALUES
  ('bot-agm', 'pa', 'agm', 'claude', 'tok-agm', '2026-01-01T00:00:00Z'),
  ('bot-plain', 'pa', 'plain', 'claude', 'tok-plain', '2026-01-01T00:00:00Z'),
  ('bot-parent', 'pa', 'parent', 'claude', 'tok-parent', '2026-01-01T00:00:00Z'),
  ('bot-kid', 'pa', 'kid', 'claude', 'tok-kid', '2026-01-01T00:00:00Z');
UPDATE bots SET managed_by = 'child', parent_bot_id = 'bot-parent' WHERE id = 'bot-kid';
INSERT INTO supervisors (id, bot_id, project_id, created_at, updated_at) VALUES ('AGM', 'bot-agm', 'pa', '2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z');
`)
	up := &rust{ready: true}
	deps.Configure(deps.Deps{DB: ro, UIToken: auth.Fixed(routeToken), Upstream: up, Standalone: true, NoUpstream: true})
	deps.SetChildAuthenticator(standaloneChildAuth{})
	t.Cleanup(deps.Reset)

	do := func(method, path string, headers ...string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, path, strings.NewReader("payload"))
		r.Host = "127.0.0.1"
		for i := 0; i+1 < len(headers); i += 2 {
			r.Header.Set(headers[i], headers[i+1])
		}
		w := httptest.NewRecorder()
		routes.Handler(http.NotFoundHandler()).ServeHTTP(w, r)
		return w
	}

	if w := do("GET", "/api/supervisor/approvals", "X-AM-Bot-Id", "bot-agm", "X-AM-Bot-Token", "tok-agm"); w.Code != http.StatusOK {
		t.Fatalf("standalone AGM on UserAndProxiedBot: want 200, got %d %s", w.Code, w.Body)
	}
	if w := do("GET", "/api/supervisor/approvals", "X-AM-Bot-Id", "bot-plain", "X-AM-Bot-Token", "tok-plain"); w.Code != http.StatusForbidden {
		t.Fatalf("standalone plain bot on UserAndProxiedBot: want 403, got %d %s", w.Code, w.Body)
	}
	if w := do("POST", "/api/fs/dirs", "X-AM-Bot-Id", "bot-plain", "X-AM-Bot-Token", "tok-plain"); w.Code != http.StatusForbidden {
		t.Fatalf("standalone plain bot on UserOnly write: want 403, got %d %s", w.Code, w.Body)
	}
	if w := do("GET", "/api/bots/bot-kid/messages", "X-AM-Child-Spawn-Id", "sp-sa", "X-AM-Child-Token", "tok-sa"); w.Code != http.StatusOK {
		t.Fatalf("standalone child own messages: want 200, got %d %s", w.Code, w.Body)
	}
	if w := do("POST", "/api/bots/bot-parent/prompt", "X-AM-Child-Spawn-Id", "sp-sa", "X-AM-Child-Token", "tok-sa"); w.Code != http.StatusOK {
		t.Fatalf("standalone child prompt parent: want 200, got %d %s", w.Code, w.Body)
	}
	if w := do("POST", "/api/pane-authorize", "X-AM-Child-Spawn-Id", "sp-sa", "X-AM-Child-Token", "tok-sa"); w.Code != http.StatusOK {
		t.Fatalf("standalone child pane-authorize: want 200, got %d %s", w.Code, w.Body)
	}
	if w := do("GET", "/api/supervisor/approvals", "X-AM-Child-Spawn-Id", "sp-sa", "X-AM-Child-Token", "tok-sa"); w.Code != http.StatusForbidden {
		t.Fatalf("standalone child on supervisor approvals: want 403, got %d %s", w.Code, w.Body)
	}
	for _, path := range []string{"/api/quota", "/api/models?kind=codex", "/api/integration-updates", "/api/upstream-updates"} {
		if w := do("GET", path, "X-AM-Child-Spawn-Id", "sp-sa", "X-AM-Child-Token", "tok-sa"); w.Code != http.StatusOK {
			t.Fatalf("standalone child GET %s: want 200, got %d %s", path, w.Code, w.Body)
		}
	}
	for _, path := range []string{"/api/quota?refresh=1", "/api/models?refresh=1"} {
		if w := do("GET", path, "X-AM-Child-Spawn-Id", "sp-sa", "X-AM-Child-Token", "tok-sa"); w.Code != http.StatusForbidden {
			t.Fatalf("standalone child GET %s: want 403, got %d %s", path, w.Code, w.Body)
		}
	}
	if len(up.seen) != 0 {
		t.Fatalf("standalone forwarded %v to upstream, want 0", up.seen)
	}
}
