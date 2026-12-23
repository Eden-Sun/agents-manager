package c6

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/auth"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps/depstest"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/routes"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/testdb"
)

const x12UI = "ui-token-for-c6-x12-tests-0123456789abcdef"

func TestX12SupervisorListDuplicatesAndBadIntegersMatchRust(t *testing.T) {
	dir, ro := testdb.Fresh(t, "")
	depstest.Live(t, deps.Deps{DB: ro, DataDir: dir, UIToken: auth.Fixed(x12UI)})
	t.Cleanup(deps.Reset)
	h := routes.Handler(http.NotFoundHandler())
	get := func(path string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		req.Host = "127.0.0.1"
		req.Header.Set("X-AM-Token", x12UI)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec
	}
	dup := func(key string) string {
		return `{"error":"bad_request","message":"Failed to deserialize query string: duplicate field ` + "`" + key + "`" + `"}`
	}
	cases := []struct{ path, body string }{
		{"/api/supervisor/approvals?id=a&id=b", dup("id")},
		{"/api/supervisor/incidents?all=1&all=0", dup("all")},
		{"/api/supervisor/incidents?limit=1&limit=2", dup("limit")},
		{"/api/supervisor/incidents?limit=", `{"error":"bad_request","message":"Failed to deserialize query string: limit: cannot parse integer from empty string"}`},
		{"/api/supervisor/assignments?status=open&status=closed", dup("status")},
		{"/api/supervisor/assignments?before=x&before=y", dup("before")},
		{"/api/supervisor/evidence?q=a&q=b", dup("q")},
		{"/api/supervisor/evidence?q=a&bot_id=x&bot_id=y", dup("bot_id")},
	}
	for _, c := range cases {
		rec := get(c.path)
		if rec.Code != http.StatusBadRequest || rec.Body.String() != c.body {
			t.Errorf("%s: got %d %s, want 400 %s", c.path, rec.Code, rec.Body.String(), c.body)
		}
	}
	for _, p := range []string{"/api/supervisor/incidents?zzz=1&zzz=2", "/api/supervisor/assignments?zzz=1&zzz=2", "/api/supervisor/leases?zzz=1&zzz=2"} {
		if rec := get(p); rec.Code != http.StatusOK {
			t.Errorf("%s: an unknown duplicated key must be ignored, got %d %s", p, rec.Code, rec.Body.String())
		}
	}
}
