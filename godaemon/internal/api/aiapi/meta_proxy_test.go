package aiapi

import (
	"bytes"
	"database/sql"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/muse"
)

const (
	museToken  = "muse-claude-token-0123456789abcdef"
	plainToken = "plain-claude-token-0123456789abcd"
)

type upstreamSeen struct {
	hits   atomic.Int64
	header atomic.Pointer[http.Header]
}

func metaProxyHarness(t *testing.T) (*upstreamSeen, http.Handler) {
	t.Helper()
	dir := t.TempDir()
	fresh, err := os.ReadFile("../../schemaguard/fresh.sql")
	if err != nil {
		t.Fatal(err)
	}
	pool, err := sql.Open("sqlite", "file:"+db.Path(dir)+"?_pragma=busy_timeout(10000)&_pragma=foreign_keys(1)")
	if err != nil {
		t.Fatal(err)
	}
	pool.SetMaxOpenConns(1)
	t.Cleanup(func() { pool.Close() })
	seed := string(fresh) + fmt.Sprintf(`
INSERT INTO projects (id, path, label, created_at) VALUES ('pa', '/tmp/pa', 'A', '2026-01-01T00:00:00Z');
INSERT INTO bots (id, project_id, name, kind, hook_token, created_at) VALUES
  ('bot-muse', 'pa', 'm', 'muse-claude', '%s', '2026-01-01T00:00:00Z'),
  ('bot-gone', 'pa', 'g', 'muse-claude', '%s', '2026-01-01T00:00:00Z'),
  ('bot-plain', 'pa', 'p', 'claude', '%s', '2026-01-01T00:00:00Z');
UPDATE bots SET deleted_at = '2026-01-02T00:00:00Z' WHERE id = 'bot-gone';
`, museToken, museToken, plainToken)
	if _, err := pool.Exec(seed); err != nil {
		t.Fatal(err)
	}
	deps.Configure(deps.Deps{DB: pool, Live: true, Standalone: true, Upstream: http.NotFoundHandler()})
	t.Cleanup(deps.Reset)
	seen := &upstreamSeen{}
	fake := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen.hits.Add(1)
		h := r.Header.Clone()
		seen.header.Store(&h)
		_, _ = io.Copy(io.Discard, r.Body)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	t.Cleanup(fake.Close)
	prev := metaProxyUpstream
	metaProxyUpstream = fake.URL
	t.Cleanup(func() { metaProxyUpstream = prev })
	return seen, metaProxyHandler()
}

func metaRequest(body []byte, headers map[string]string) *http.Request {
	r := httptest.NewRequest(http.MethodPost, "/api/meta-proxy/v1/messages", bytes.NewReader(body))
	for k, v := range headers {
		r.Header.Set(k, v)
	}
	return r
}

func TestMetaProxyRejectsCallersThatAreNotMuseClaudeBots(t *testing.T) {
	seen, h := metaProxyHarness(t)
	cases := []struct {
		name    string
		headers map[string]string
		status  int
	}{
		{"no credential", map[string]string{"X-Api-Key": "k"}, http.StatusUnauthorized},
		{"malformed", map[string]string{"X-Api-Key": "k", muse.MetaProxyAuthHeader: "bot-muse"}, http.StatusUnauthorized},
		{"wrong token", map[string]string{"X-Api-Key": "k", muse.MetaProxyAuthHeader: "bot-muse:" + plainToken}, http.StatusUnauthorized},
		{"unknown bot", map[string]string{"X-Api-Key": "k", muse.MetaProxyAuthHeader: "bot-nope:" + museToken}, http.StatusUnauthorized},
		{"deleted bot", map[string]string{"X-Api-Key": "k", muse.MetaProxyAuthHeader: "bot-gone:" + museToken}, http.StatusUnauthorized},
		{"other kind", map[string]string{"X-Api-Key": "k", muse.MetaProxyAuthHeader: "bot-plain:" + plainToken}, http.StatusForbidden},
		{"bot headers only", map[string]string{"X-Api-Key": "k", "X-AM-Bot-Id": "bot-muse", "X-AM-Bot-Token": museToken}, http.StatusUnauthorized},
	}
	for _, c := range cases {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, metaRequest([]byte(`{}`), c.headers))
		if w.Code != c.status {
			t.Errorf("%s: got %d want %d (%s)", c.name, w.Code, c.status, w.Body.String())
		}
	}
	if n := seen.hits.Load(); n != 0 {
		t.Fatalf("rejected callers must not reach upstream, got %d hits", n)
	}
}

func TestMetaProxyForwardsOnlyAllowlistedHeaders(t *testing.T) {
	seen, h := metaProxyHarness(t)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, metaRequest([]byte(`{"model":"x"}`), map[string]string{
		muse.MetaProxyAuthHeader: "bot-muse:" + museToken,
		"Authorization":          "Bearer upstream-key",
		"Anthropic-Version":      "2023-06-01",
		"Anthropic-Beta":         "b1",
		"Content-Type":           "application/json",
		"Accept":                 "application/json",
		"User-Agent":             "claude-cli/test",
		"Cookie":                 "session=secret",
		"X-AM-Token":             "ui-secret",
		"X-AM-Bot-Token":         museToken,
		"X-Forwarded-For":        "10.0.0.1",
	}))
	if w.Code != http.StatusOK || seen.hits.Load() != 1 {
		t.Fatalf("valid muse-claude caller must pass: %d %s hits=%d", w.Code, w.Body.String(), seen.hits.Load())
	}
	got := *seen.header.Load()
	for _, k := range []string{"Authorization", "Anthropic-Version", "Anthropic-Beta", "Content-Type", "Accept", "User-Agent"} {
		if got.Get(k) == "" {
			t.Errorf("%s must be forwarded", k)
		}
	}
	for k, v := range got {
		if strings.HasPrefix(strings.ToLower(k), "x-am-") || k == "Cookie" || k == "X-Forwarded-For" {
			t.Errorf("%s must not be forwarded upstream: %v", k, v)
		}
		for _, val := range v {
			if strings.Contains(val, museToken) {
				t.Errorf("bot token leaked upstream in %s", k)
			}
		}
	}
}

func TestMetaProxyRejectsOversizeBodyBeforeUpstream(t *testing.T) {
	seen, h := metaProxyHarness(t)
	auth := map[string]string{muse.MetaProxyAuthHeader: "bot-muse:" + museToken, "X-Api-Key": "k"}
	big := bytes.Repeat([]byte("a"), metaProxyMaxBody+1)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, metaRequest(big, auth))
	if w.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("declared oversize: got %d", w.Code)
	}
	r := metaRequest(big, auth)
	r.ContentLength = -1
	w = httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("chunked oversize: got %d", w.Code)
	}
	if n := seen.hits.Load(); n != 0 {
		t.Fatalf("oversize bodies must not reach upstream, got %d hits", n)
	}
}
