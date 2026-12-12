package auth

import (
	"context"
	"database/sql"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/contract"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/schemaguard"
)

const (
	uiToken    = "ui-token-for-tests-0123456789abcdef"
	botToken   = "bot-token-alpha-0123456789abcdef"
	otherToken = "bot-token-beta-0123456789abcdef00"
	goneToken  = "bot-token-gone-0123456789abcdef0"
	svcToken   = "service-token-0123456789abcdef00"
	fixture    = "../../contract/fixtures/scope_matrix.json"
)

func newResolver(t *testing.T) Resolver {
	t.Helper()
	return newResolverWith(t, "")
}

func newResolverWith(t *testing.T, extra string) Resolver {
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
INSERT INTO projects (id, path, label, created_at) VALUES
  ('pa', '/tmp/pa', 'A', '2026-01-01T00:00:00Z'),
  ('pb', '/tmp/pb', 'B', '2026-01-01T00:00:00Z');
INSERT INTO bots (id, project_id, name, kind, hook_token, created_at) VALUES
  ('bot-a', 'pa', 'a', 'claude', '%s', '2026-01-01T00:00:00Z'),
  ('bot-b', 'pb', 'b', 'claude', '%s', '2026-01-01T00:00:00Z'),
  ('bot-r', 'pa', 'r', 'claude', '%s', '2026-01-01T00:00:00Z'),
  ('bot-x', 'pa', 'x', 'claude', '%s', '2026-01-01T00:00:00Z');
UPDATE bots SET deleted_at = '2026-01-02T00:00:00Z' WHERE id = 'bot-x';
INSERT INTO shared_bots (bot_id, profile, workspace, created_at) VALUES ('bot-r', 'restricted', '/tmp/r', '2026-01-01T00:00:00Z');
`, schemaguard.PinnedVersion, botToken, otherToken, botToken, goneToken) + extra
	if _, err := rw.Exec(seed); err != nil {
		t.Fatal(err)
	}
	rw.Close()
	ro, err := db.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ro.Close() })
	return Resolver{DB: ro, UIToken: Fixed(uiToken), ServiceTokens: map[string]Token{"daemon-swap": Fixed(svcToken)}}
}

func call(rv Resolver, method, path string, headers map[string]string) *httptest.ResponseRecorder {
	h := Middleware(rv)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusOK) }))
	req := httptest.NewRequest(method, path, nil)
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func botHeaders(id, token string) map[string]string {
	return map[string]string{"X-AM-Bot-Id": id, "X-AM-Bot-Token": token}
}

func userHeaders() map[string]string {
	return map[string]string{"X-AM-Token": uiToken}
}

func TestUserNeedsTheUITokenExactly(t *testing.T) {
	rv := newResolver(t)
	if rec := call(rv, "GET", "/api/state", userHeaders()); rec.Code != http.StatusOK {
		t.Fatalf("user with UI token: %d", rec.Code)
	}
	if rec := call(rv, "GET", "/api/state", map[string]string{"X-AM-Token": "nope"}); rec.Code != http.StatusUnauthorized {
		t.Fatalf("wrong UI token: %d", rec.Code)
	}
	if rec := call(rv, "GET", "/api/state", nil); rec.Code != http.StatusUnauthorized || rec.Body.String() != bodyUnauthorized {
		t.Fatalf("no credential: %d %s", rec.Code, rec.Body.String())
	}
}

func TestBotCredentialFailuresAre401(t *testing.T) {
	rv := newResolver(t)
	cases := map[string]map[string]string{
		"wrong token":     botHeaders("bot-a", otherToken),
		"unknown bot":     botHeaders("bot-zz", botToken),
		"deleted bot":     botHeaders("bot-x", goneToken),
		"missing token":   {"X-AM-Bot-Id": "bot-a"},
		"bot and ui":      {"X-AM-Bot-Id": "bot-a", "X-AM-Bot-Token": botToken, "X-AM-Token": uiToken},
		"bot and service": {"X-AM-Bot-Id": "bot-a", "X-AM-Bot-Token": botToken, "X-AM-Service-Id": "daemon-swap", "X-AM-Service-Token": svcToken},
	}
	for name, h := range cases {
		if rec := call(rv, "GET", "/api/state", h); rec.Code != http.StatusUnauthorized {
			t.Errorf("%s: want 401, got %d", name, rec.Code)
		}
	}
}

func TestRestrictedBotIsForbiddenWithItsReason(t *testing.T) {
	rv := newResolver(t)
	rec := call(rv, "GET", "/api/state", botHeaders("bot-r", botToken))
	if rec.Code != http.StatusForbidden || rec.Body.String() != bodyRestricted {
		t.Fatalf("restricted bot: %d %s", rec.Code, rec.Body.String())
	}
}

func TestServiceScopeIsExact(t *testing.T) {
	rv := newResolver(t)
	svc := map[string]string{"X-AM-Service-Id": "daemon-swap", "X-AM-Service-Token": svcToken}
	if rec := call(rv, "GET", "/api/supervisor/state", svc); rec.Code != http.StatusOK {
		t.Fatalf("daemon-swap state: %d", rec.Code)
	}
	if rec := call(rv, "GET", "/api/bots", svc); rec.Code != http.StatusForbidden {
		t.Fatalf("daemon-swap bots: want 403, got %d", rec.Code)
	}
	bad := map[string]string{"X-AM-Service-Id": "daemon-swap", "X-AM-Service-Token": "wrong"}
	if rec := call(rv, "GET", "/api/supervisor/state", bad); rec.Code != http.StatusUnauthorized {
		t.Fatalf("bad service token: want 401, got %d", rec.Code)
	}
}

type testChildAuth struct {
	calls int
}

func (*testChildAuth) ChildAuthWired() bool { return true }

func (a *testChildAuth) AuthenticateChild(_ context.Context, spawn, token string) (string, string, int) {
	a.calls++
	if spawn != "test-spawn" || token != "test-child-token" {
		return "", "", http.StatusUnauthorized
	}
	return "test-child", "bot-a", 0
}

func TestChildCredentialsResolveToTheChildAndRejectMixedProof(t *testing.T) {
	rv := newResolver(t)
	proof := map[string]string{headerChildSpawn: "test-spawn", headerChildToken: "test-child-token"}
	if rec := call(rv, http.MethodGet, "/api/state", proof); rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("child without authenticator: want 503, got %d", rec.Code)
	}
	child := &testChildAuth{}
	rv.Child = child
	if rec := call(rv, http.MethodGet, "/api/state", map[string]string{headerChildSpawn: "unknown", headerChildToken: "test-child-token"}); rec.Code != http.StatusUnauthorized {
		t.Fatalf("unknown child spawn: want 401, got %d", rec.Code)
	}

	req := httptest.NewRequest(http.MethodGet, "/api/state", nil)
	for key, value := range proof {
		req.Header.Set(key, value)
	}
	got, rej := rv.Authorize(req)
	want := Principal{Kind: Child, ChildID: "test-child", ParentBotID: "bot-a"}
	if got != want || rej != nil || child.calls != 2 {
		t.Fatalf("valid child: principal=%+v rejection=%+v auth calls=%d", got, rej, child.calls)
	}
	for _, header := range []string{headerUIToken, headerBotToken} {
		mixed := req.Clone(req.Context())
		mixed.Header.Set(header, uiToken)
		if principal, rej := rv.Authorize(mixed); principal != (Principal{}) || rej == nil || rej.Status != http.StatusUnauthorized || child.calls != 2 {
			t.Errorf("mixed %s: principal=%+v rejection=%+v auth calls=%d", header, principal, rej, child.calls)
		}
	}
	if !CarriesChildCredentials(http.Header{"X-Am-Child-Token": {"test-child-token"}}) {
		t.Fatal("child token header not detected")
	}
	if IsUserRequest(http.Header{"X-Am-Token": {uiToken}, "X-Am-Child-Token": {"test-child-token"}}, Fixed(uiToken)) {
		t.Fatal("user request carrying child credentials must not count as a user request")
	}
}

func TestVoiceTranscriptionIsUserOnly(t *testing.T) {
	rv := newResolver(t)
	path := "/api/bots/bot-a/voice/transcriptions"
	h := botHeaders("bot-a", botToken)
	rec := call(rv, "POST", path, h)
	if rec.Code != http.StatusForbidden || rec.Body.String() != bodyUserOnly {
		t.Fatalf("bot voice: %d %s", rec.Code, rec.Body.String())
	}
	if rec := call(rv, "POST", path, nil); rec.Code != http.StatusForbidden {
		t.Fatalf("no UI token voice: want 403, got %d", rec.Code)
	}
	if rec := call(rv, "POST", path, userHeaders()); rec.Code != http.StatusOK {
		t.Fatalf("user voice: want 200, got %d", rec.Code)
	}
}

func TestSessionAndStreamsAreNotForBots(t *testing.T) {
	rv := newResolver(t)
	if rec := call(rv, "GET", "/api/session", botHeaders("bot-a", botToken)); rec.Code != http.StatusForbidden {
		t.Fatalf("bot session: want 403, got %d", rec.Code)
	}
	if rec := call(rv, "GET", "/ws", botHeaders("bot-a", botToken)); rec.Code != http.StatusUnauthorized {
		t.Fatalf("bot ws: want 401, got %d", rec.Code)
	}
}

func TestRequireChecksKindFromContext(t *testing.T) {
	rv := newResolver(t)
	h := Require(User)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusOK) }))
	wrapped := Middleware(rv)(h)
	rec := httptest.NewRecorder()
	wrapped.ServeHTTP(rec, httptest.NewRequest("GET", "/api/state", nil))
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("no credential: %d", rec.Code)
	}
	rec = httptest.NewRecorder()
	req := httptest.NewRequest("GET", "/api/model-mode", nil)
	req.Header.Set("X-AM-Bot-Id", "bot-a")
	req.Header.Set("X-AM-Bot-Token", botToken)
	wrapped.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden || rec.Body.String() != bodyUserOnly {
		t.Fatalf("bot on user-only Require: %d %s", rec.Code, rec.Body.String())
	}
}

func TestLoadUIToken(t *testing.T) {
	dir := t.TempDir()
	if _, err := LoadUIToken(dir); err == nil {
		t.Fatal("missing ui-token file must fail")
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
		t.Fatalf("LoadUIToken: %q %v", got, err)
	}
}

func TestScopeMatrixGETTableAgreesWithRust(t *testing.T) {
	cases, err := contract.LoadCases(fixture)
	if err != nil {
		t.Fatal(err)
	}
	rv := newResolver(t)
	fill := strings.NewReplacer("$BOT_B", "bot-b", "$PROJECT_B", "pb")
	byExpect := map[string][2]int{}
	var total, agree, authOnly int
	for _, c := range cases {
		if c.Method != "GET" {
			continue
		}
		total++
		headers := userHeaders()
		if c.Principal == "bot" {
			headers = botHeaders("bot-a", botToken)
		}
		if c.Upgrade {
			headers["Connection"] = "Upgrade"
			headers["Upgrade"] = "websocket"
		}
		rec := call(rv, c.Method, fill.Replace(c.Target), headers)
		ok, err := contract.Matches(c.Expect, rec.Code, rec.Body.String())
		if err != nil {
			t.Fatal(err)
		}
		counts := byExpect[c.Expect]
		counts[1]++
		if c.Expect == "not_found" && rec.Code == http.StatusOK {
			authOnly++
			ok = true
		}
		if ok {
			agree++
			counts[0]++
		} else {
			t.Errorf("%s %s %s: want %s, got %d %s", c.Principal, c.Method, c.Target, c.Expect, rec.Code, rec.Body.String())
		}
		byExpect[c.Expect] = counts
	}
	t.Logf("GET rows: %d, agree: %d, of which auth passes and the handler decides (not_found): %d", total, agree, authOnly)
	for expect, counts := range byExpect {
		t.Logf("  %-22s %d/%d", expect, counts[0], counts[1])
	}
	if total != 318 {
		t.Fatalf("fixture GET rows: want 318, got %d", total)
	}
}

func TestABlankOrNonASCIIBotHeaderNeverResolvesAsTheUser(t *testing.T) {
	rv := newResolver(t)
	for _, raw := range []string{"", "   ", "\xffbot-a", "bot-a\x01", "機器人"} {
		for name, h := range map[string]map[string]string{
			"id only":       {"X-AM-Bot-Id": raw},
			"id with token": {"X-AM-Bot-Id": raw, "X-AM-Bot-Token": botToken},
			"id with ui":    {"X-AM-Bot-Id": raw, "X-AM-Token": uiToken},
			"token with ui": {"X-AM-Bot-Token": raw, "X-AM-Token": uiToken},
		} {
			if rec := call(rv, "GET", "/api/state", h); rec.Code != http.StatusUnauthorized {
				t.Errorf("%s with header %q: want 401, got %d", name, raw, rec.Code)
			}
		}
	}
}

var unicodeSpaceEdges = []string{" ", "　", " ", "\u0085", "\x7f"}

func TestABotIDOrTokenEdgedWithUnicodeSpaceIs401(t *testing.T) {
	rv := newResolver(t)
	if rec := call(rv, "GET", "/api/state", botHeaders("bot-a", botToken)); rec.Code != http.StatusOK {
		t.Fatalf("the clean credential must resolve: %d", rec.Code)
	}
	for _, sp := range unicodeSpaceEdges {
		for name, h := range map[string]map[string]string{
			"id before":    botHeaders(sp+"bot-a", botToken),
			"id after":     botHeaders("bot-a"+sp, botToken),
			"token before": botHeaders("bot-a", sp+botToken),
			"token after":  botHeaders("bot-a", botToken+sp),
		} {
			if rec := call(rv, "GET", "/api/state", h); rec.Code != http.StatusUnauthorized {
				t.Errorf("%s %q: want 401, got %d", name, sp, rec.Code)
			}
		}
	}
}

func TestAServiceIDOrTokenEdgedWithUnicodeSpaceIs401(t *testing.T) {
	rv := newResolver(t)
	svc := func(id, tok string) map[string]string {
		return map[string]string{"X-AM-Service-Id": id, "X-AM-Service-Token": tok}
	}
	if rec := call(rv, "GET", "/api/supervisor/state", svc("daemon-swap", svcToken)); rec.Code != http.StatusOK {
		t.Fatalf("the clean service credential must resolve: %d", rec.Code)
	}
	for _, sp := range unicodeSpaceEdges {
		for name, h := range map[string]map[string]string{
			"id before":    svc(sp+"daemon-swap", svcToken),
			"id after":     svc("daemon-swap"+sp, svcToken),
			"token before": svc("daemon-swap", sp+svcToken),
			"token after":  svc("daemon-swap", svcToken+sp),
		} {
			if rec := call(rv, "GET", "/api/supervisor/state", h); rec.Code != http.StatusUnauthorized {
				t.Errorf("%s %q: want 401, got %d", name, sp, rec.Code)
			}
		}
	}
}

func TestASCIISpaceAroundACredentialIsStillTrimmed(t *testing.T) {
	rv := newResolver(t)
	if rec := call(rv, "GET", "/api/state", botHeaders("\tbot-a ", " "+botToken+"\t")); rec.Code != http.StatusOK {
		t.Fatalf("ASCII space and tab are trimmed like Rust str::trim: %d", rec.Code)
	}
}

func TestAStoredCredentialWithANonVisibleByteCanNeverBePresented(t *testing.T) {
	rv := newResolverWith(t, `
INSERT INTO bots (id, project_id, name, kind, hook_token, created_at) VALUES
  ('bot-d', 'pa', 'd', 'claude', 'del-token-0123456789abcdef' || char(127), '2026-01-01T00:00:00Z'),
  ('bot-n', 'pa', 'n', 'claude', 'nbsp-token-0123456789abcdef' || char(160), '2026-01-01T00:00:00Z');
`)
	for id, tok := range map[string]string{"bot-d": "del-token-0123456789abcdef\x7f", "bot-n": "nbsp-token-0123456789abcdef "} {
		if rec := call(rv, "GET", "/api/state", botHeaders(id, tok)); rec.Code != http.StatusUnauthorized {
			t.Errorf("%s with its exact stored token: want 401 like Rust to_str, got %d", id, rec.Code)
		}
	}
}
