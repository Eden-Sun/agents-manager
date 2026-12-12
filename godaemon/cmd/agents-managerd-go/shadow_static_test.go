package main

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"testing/fstest"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps"
)

func TestShadowModeAnswersTheShellOnFrontendRoutesOnly(t *testing.T) {
	deps.Configure(deps.Deps{Upstream: shadowReject(), Standalone: true})
	t.Cleanup(deps.Reset)
	web := fstest.MapFS{"index.html": {Data: []byte("<html>")}}
	h := shadowHandler(web, func() bool { return true })
	do := func(method, path string) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(method, path, nil)
		req.Host = "127.0.0.1:7791"
		req.RemoteAddr = "127.0.0.1:40000"
		h.ServeHTTP(rec, req)
		return rec
	}
	for _, p := range []string{"/settings", "/bots/abc"} {
		if rec := do(http.MethodGet, p); rec.Code != http.StatusOK || rec.Body.String() != "<html>" {
			t.Fatalf("shadow GET %s = %d %q, want the shell", p, rec.Code, rec.Body.String())
		}
	}
	if rec := do(http.MethodGet, "/hook/x"); rec.Body.String() == "<html>" {
		t.Fatalf("shadow GET /hook/x answered the shell")
	}
	if rec := do(http.MethodPost, "/settings"); rec.Body.String() == "<html>" {
		t.Fatalf("shadow POST /settings answered the shell")
	}
}
