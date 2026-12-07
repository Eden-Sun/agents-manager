package auth

import (
	"database/sql"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/contract"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/schemaguard"
)

const (
	uiToken   = "ui-token-for-tests-0123456789abcdef"
	botToken  = "bot-token-alpha-0123456789abcdef"
	goneToken = "bot-token-gone-0123456789abcdef0"
)

func newResolver(t *testing.T) (Resolver, *sql.DB) {
	t.Helper()
	dir := t.TempDir()
	fresh, err := os.ReadFile("../schemaguard/fresh.sql")
	if err != nil {
		t.Fatal(err)
	}
	rw, err := sql.Open("sqlite", "file:"+db.Path(dir)+"?_pragma=busy_timeout(10000)&_pragma=foreign_keys(1)&_pragma=journal_mode(WAL)")
	if err != nil {
		t.Fatal(err)
	}
	rw.SetMaxOpenConns(1)
	if _, err := rw.Exec(string(fresh)); err != nil {
		t.Fatal(err)
	}
	seed := fmt.Sprintf(`
PRAGMA user_version = %d;
INSERT INTO projects (id, path, label, created_at) VALUES ('p1', '/tmp/p1', 'p1', '2026-01-01T00:00:00Z');
INSERT INTO bots (id, project_id, name, kind, hook_token, created_at) VALUES
  ('bot-a', 'p1', 'a', 'claude', '%s', '2026-01-01T00:00:00Z'),
  ('bot-r', 'p1', 'r', 'claude', '%s', '2026-01-01T00:00:00Z'),
  ('bot-x', 'p1', 'x', 'claude', '%s', '2026-01-01T00:00:00Z');
UPDATE bots SET deleted_at = '2026-01-02T00:00:00Z' WHERE id = 'bot-x';
INSERT INTO shared_bots (bot_id, profile, workspace, created_at) VALUES ('bot-r', 'restricted', '/tmp/r', '2026-01-01T00:00:00Z');
`, schemaguard.PinnedVersion, botToken, botToken, goneToken)
	if _, err := rw.Exec(seed); err != nil {
		t.Fatal(err)
	}
	rw.Close()
	ro, err := db.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ro.Close() })
	return Resolver{DB: ro, UIToken: uiToken}, ro
}

func req(headers map[string]string) *http.Request {
	r := httptest.NewRequest(http.MethodGet, "/api/state", nil)
	for k, v := range headers {
		r.Header.Set(k, v)
	}
	return r
}

func wantRejection(t *testing.T, rej *Rejection, status int, body string) {
	t.Helper()
	if rej == nil {
		t.Fatalf("want rejection %d, got none", status)
	}
	if rej.Status != status || rej.Body != body {
		t.Fatalf("rejection = %d %q, want %d %q", rej.Status, rej.Body, status, body)
	}
}

func TestUserNeedsTheUITokenExactly(t *testing.T) {
	rv, _ := newResolver(t)
	p, rej := rv.Resolve(req(map[string]string{"X-AM-Token": uiToken}))
	if rej != nil || p.Kind != User {
		t.Fatalf("user = %+v rej=%+v", p, rej)
	}
	for _, h := range []map[string]string{
		{},
		{"X-AM-Token": "wrong"},
		{"X-AM-Token": uiToken + " "},
	} {
		_, rej := rv.Resolve(req(h))
		wantRejection(t, rej, http.StatusUnauthorized, bodyUnauthorized)
	}
}

func TestBotWithValidTokenIsTheBot(t *testing.T) {
	rv, _ := newResolver(t)
	p, rej := rv.Resolve(req(map[string]string{"X-AM-Bot-Id": " bot-a ", "X-AM-Bot-Token": " " + botToken + " "}))
	if rej != nil || p.Kind != Bot || p.BotID != "bot-a" {
		t.Fatalf("bot = %+v rej=%+v", p, rej)
	}
}

func TestBotCredentialFailuresAre401(t *testing.T) {
	rv, _ := newResolver(t)
	cases := map[string]map[string]string{
		"wrong token":        {"X-AM-Bot-Id": "bot-a", "X-AM-Bot-Token": "nope"},
		"unknown bot":        {"X-AM-Bot-Id": "bot-zz", "X-AM-Bot-Token": botToken},
		"deleted bot":        {"X-AM-Bot-Id": "bot-x", "X-AM-Bot-Token": goneToken},
		"token only":         {"X-AM-Bot-Token": botToken},
		"id only":            {"X-AM-Bot-Id": "bot-a"},
		"blank token":        {"X-AM-Bot-Id": "bot-a", "X-AM-Bot-Token": "   "},
		"bot id plus ui":     {"X-AM-Bot-Id": "bot-a", "X-AM-Bot-Token": botToken, "X-AM-Token": uiToken},
		"token plus ui only": {"X-AM-Bot-Token": botToken, "X-AM-Token": uiToken},
	}
	for name, h := range cases {
		t.Run(name, func(t *testing.T) {
			_, rej := rv.Resolve(req(h))
			wantRejection(t, rej, http.StatusUnauthorized, bodyUnauthorized)
		})
	}
}

func TestRestrictedBotIsForbiddenWithItsReason(t *testing.T) {
	rv, _ := newResolver(t)
	_, rej := rv.Resolve(req(map[string]string{"X-AM-Bot-Id": "bot-r", "X-AM-Bot-Token": botToken}))
	wantRejection(t, rej, http.StatusForbidden, bodyRestricted)
}

func TestDatabaseFailureIs503WithoutBody(t *testing.T) {
	rv, ro := newResolver(t)
	ro.Close()
	_, rej := rv.Resolve(req(map[string]string{"X-AM-Bot-Id": "bot-a", "X-AM-Bot-Token": botToken}))
	wantRejection(t, rej, http.StatusServiceUnavailable, "")
}

func TestServiceAndChildHeadersAreRefusedUntilPorted(t *testing.T) {
	rv, _ := newResolver(t)
	for _, h := range []map[string]string{
		{"X-AM-Service-Id": "daemon-swap", "X-AM-Service-Token": "x"},
		{"X-AM-Child-Spawn-Id": "s", "X-AM-Child-Token": "t"},
		{"X-AM-Token": uiToken, "X-AM-Service-Id": "daemon-swap"},
	} {
		_, rej := rv.Resolve(req(h))
		wantRejection(t, rej, http.StatusUnauthorized, bodyUnauthorized)
	}
}

func TestMiddlewareStoresThePrincipalOrStops(t *testing.T) {
	rv, _ := newResolver(t)
	var seen Principal
	var ok bool
	h := Middleware(rv)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen, ok = FromContext(r.Context())
		w.WriteHeader(http.StatusNoContent)
	}))

	botReq := httptest.NewRequest(http.MethodGet, "/api/model-mode", nil)
	botReq.Header.Set("X-AM-Bot-Id", "bot-a")
	botReq.Header.Set("X-AM-Bot-Token", botToken)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, botReq)
	if w.Code != http.StatusForbidden || w.Body.String() != bodyUserOnly {
		t.Fatalf("bot on GET /api/model-mode = %d %q, want user_only 403", w.Code, w.Body.String())
	}
	w = httptest.NewRecorder()
	h.ServeHTTP(w, req(map[string]string{"X-AM-Bot-Id": "bot-a", "X-AM-Bot-Token": botToken}))
	if w.Code != http.StatusNoContent || seen.Kind != Bot {
		t.Fatalf("bot on an unlisted route = %d %+v", w.Code, seen)
	}

	w = httptest.NewRecorder()
	h.ServeHTTP(w, req(map[string]string{"X-AM-Token": uiToken}))
	if w.Code != http.StatusNoContent || !ok || seen.Kind != User {
		t.Fatalf("user = %d ok=%v %+v", w.Code, ok, seen)
	}

	w = httptest.NewRecorder()
	h.ServeHTTP(w, req(nil))
	if w.Code != http.StatusUnauthorized || w.Body.String() != bodyUnauthorized {
		t.Fatalf("anonymous = %d %q", w.Code, w.Body.String())
	}
}

func TestRequireChecksKindFromContext(t *testing.T) {
	userOnly := Require(User)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	w := httptest.NewRecorder()
	userOnly.ServeHTTP(w, req(nil))
	if w.Code != http.StatusUnauthorized {
		t.Fatalf("no principal = %d", w.Code)
	}
	rv, _ := newResolver(t)
	chain := Middleware(rv)(Require(User)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusOK) })))
	w = httptest.NewRecorder()
	chain.ServeHTTP(w, req(map[string]string{"X-AM-Bot-Id": "bot-a", "X-AM-Bot-Token": botToken}))
	if w.Code != http.StatusForbidden {
		t.Fatalf("bot through Require(User) = %d", w.Code)
	}
}

func TestLoadUIToken(t *testing.T) {
	dir := t.TempDir()
	if _, err := LoadUIToken(dir); err == nil {
		t.Fatal("missing ui-token must fail")
	}
	if err := os.WriteFile(filepath.Join(dir, "ui-token"), []byte("  \n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadUIToken(dir); err == nil {
		t.Fatal("blank ui-token must fail")
	}
	if err := os.WriteFile(filepath.Join(dir, "ui-token"), []byte(uiToken+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	got, err := LoadUIToken(dir)
	if err != nil || got != uiToken {
		t.Fatalf("token = %q, %v", got, err)
	}
}

func TestBotIsDeniedEveryUserPolicyRoute(t *testing.T) {
	bot := Principal{Kind: Bot, BotID: "bot-a"}
	cases := []struct {
		method, path string
		denied       bool
	}{
		{http.MethodGet, "/api/model-mode", true},
		{http.MethodPut, "/api/settings/auto-update", true},
		{http.MethodGet, "/api/bots/bot-b/base-snapshot", true},
		{http.MethodGet, "/api/bots/%62ot-b/base-snapshot", true},
		{http.MethodHead, "/api/model-mode", true},
		{http.MethodGet, "/api/quota", false},
		{http.MethodGet, "/api/quota?refresh=1", true},
		{http.MethodGet, "/api/models?refresh=yes", true},
		{http.MethodGet, "/api/models?refresh=0", false},
		{http.MethodGet, "/api/state", false},
	}
	for _, c := range cases {
		u, err := url.Parse(c.path)
		if err != nil {
			t.Fatal(err)
		}
		rej := denyBot(bot, c.method, u)
		if (rej != nil) != c.denied {
			t.Errorf("%s %s denied=%v, want %v", c.method, c.path, rej != nil, c.denied)
		}
		if rej != nil && rej.Body != bodyUserOnly {
			t.Errorf("%s %s body = %q", c.method, c.path, rej.Body)
		}
	}
	if rej := denyBot(Principal{Kind: User}, http.MethodGet, &url.URL{Path: "/api/model-mode"}); rej != nil {
		t.Fatal("user must not be denied by bot policy")
	}
}

func TestFixtureBotRowsAgreeWithTheRustFence(t *testing.T) {
	cases, err := contract.LoadCases("../../contract/fixtures/scope_matrix.json")
	if err != nil {
		t.Fatal(err)
	}
	tally := map[string]int{}
	for _, c := range cases {
		if c.Principal != "bot" || c.Method != http.MethodGet {
			continue
		}
		path := strings.NewReplacer("{id}", "bot-b", "{name}", "n", "{host}", "h").Replace(c.Path)
		u, err := url.Parse(path)
		if err != nil {
			t.Fatal(err)
		}
		rej := denyBot(Principal{Kind: Bot, BotID: "bot-a"}, c.Method, u)
		switch c.Expect {
		case "user_only":
			if rej == nil {
				t.Errorf("GET %s: Rust says user_only, Go lets the bot through", c.Path)
			}
			tally["user_only ok"]++
		case "allow", "allow_or_not_found", "not_found", "unauthorized":
			if rej != nil {
				t.Errorf("GET %s: Rust says %s, Go denies the bot", c.Path, c.Expect)
			}
			tally["allowed ok"]++
		case "role_required", "forbidden":
			if rej != nil {
				tally["denied by table"]++
			} else {
				tally["left to route scope"]++
			}
		}
	}
	t.Logf("GET bot fixture rows: %v", tally)
}
