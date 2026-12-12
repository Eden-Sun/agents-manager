package main

import (
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/auth"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/routes"
)

func p3p18Request(h http.Handler, method, path, body string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, path, strings.NewReader(body))
	r.Header.Set("X-AM-Token", "fixture-proj-reads")
	r.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

func TestShadowGitForwardsAllFourRoutesWithoutExecutingGit(t *testing.T) {
	c := shadowCore(t, nil)
	checkout := t.TempDir()
	marker := filepath.Join(checkout, "fixture.txt")
	if err := os.WriteFile(marker, []byte("unaltered"), 0o600); err != nil {
		t.Fatal(err)
	}
	l12Exec(t, c, "INSERT INTO projects (id,path,label,host,created_at) VALUES ('p',?,'fixture','local','2026-12-01T00:00:00Z')", checkout)
	before := c.deny.Calls()
	for _, tc := range []struct{ method, suffix, body string }{
		{http.MethodGet, "", ""},
		{http.MethodPost, "/commit", `{"message":"fixture"}`},
		{http.MethodPost, "/push", ""},
		{http.MethodPost, "/pull", ""},
	} {
		t.Run(tc.method+tc.suffix, func(t *testing.T) {
			path := "/api/projects/p/git" + tc.suffix
			calls := 0
			deps.Configure(deps.Deps{DB: c.conn, UIToken: auth.Fixed("fixture-proj-reads"), Standalone: true,
				Upstream: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					calls++
					body, err := io.ReadAll(r.Body)
					if r.Method != tc.method || r.URL.Path != path || err != nil || string(body) != tc.body {
						t.Errorf("upstream received %s %s body %q (%v)", r.Method, r.URL.Path, body, err)
					}
					w.WriteHeader(http.StatusTeapot)
				})})
			w := p3p18Request(routes.Handler(http.NotFoundHandler()), tc.method, path, tc.body)
			if w.Code != http.StatusTeapot || calls != 1 || c.deny.Calls() != before {
				t.Errorf("status = %d, upstream calls = %d, denied effects = %d, body = %s", w.Code, calls, c.deny.Calls()-before, w.Body)
			}
			got, err := os.ReadFile(marker)
			if err != nil || string(got) != "unaltered" {
				t.Errorf("checkout contents = %q, %v", got, err)
			}
		})
	}
}

func TestShadowGitHubRefreshAndReadsStayOnTheDenyPort(t *testing.T) {
	c := shadowCore(t, nil)
	l12Exec(t, c, "INSERT INTO projects (id,path,label,host,created_at) VALUES ('p',?,'fixture','local','2026-12-01T00:00:00Z')", t.TempDir())
	deps.Configure(deps.Deps{DB: c.conn, UIToken: auth.Fixed("fixture-proj-reads"), Standalone: true,
		Upstream: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			t.Errorf("shadow GitHub forwarded %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusTeapot)
		})})
	h := routes.Handler(http.NotFoundHandler())
	for _, tc := range []struct {
		method, suffix, body string
		status               int
	}{
		{http.MethodPost, "/github/refresh", `"github":null`, http.StatusOK},
		{http.MethodGet, "/submodules", `"error":"upstream"`, http.StatusBadGateway},
		{http.MethodGet, "/issues", `"message":"project has no GitHub origin"`, http.StatusBadRequest},
		{http.MethodGet, "/issues/7", `"message":"project has no GitHub origin"`, http.StatusBadRequest},
	} {
		t.Run(tc.suffix[1:], func(t *testing.T) {
			before := c.deny.CallsFor("host exec")
			w := p3p18Request(h, tc.method, "/api/projects/p"+tc.suffix, "")
			if w.Code != tc.status || !strings.Contains(w.Body.String(), tc.body) || c.deny.CallsFor("host exec")-before != 1 {
				t.Errorf("status = %d, body = %s, host exec refusals = %d; want %d, %s and one refusal", w.Code, w.Body, c.deny.CallsFor("host exec")-before, tc.status, tc.body)
			}
		})
	}
}
