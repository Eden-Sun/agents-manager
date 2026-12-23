package prefs_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	_ "github.com/Eden-Sun/agents-manager/godaemon/internal/api/prefs"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/auth"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/routes"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/testdb"
)

type unreadableUnauthorizedBody struct{ reads int }

func (b *unreadableUnauthorizedBody) Read([]byte) (int, error) {
	b.reads++
	return 0, errors.New("malformed fixture body")
}

func TestBodyRejectionsPrecedeTheHandler(t *testing.T) {
	dir, ro := testdb.Fresh(t, "")
	var events []string
	deps.SetEmitter(&deps.Emitter{Local: func(_ context.Context, kind string, _ any) error {
		events = append(events, kind)
		return nil
	}})
	t.Cleanup(func() { deps.SetEmitter(nil) })
	const credential = "fixture-ui-token"
	const method, path = "PUT", "/api/kinds/missing/disabled"
	upstreamCalls := 0
	caller := auth.Resolver{DB: ro, UIToken: auth.Fixed(credential)}
	upstream := auth.Middleware(caller)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("unexpected authorized upstream request: %s %s", r.Method, r.URL.Path)
		w.WriteHeader(http.StatusTeapot)
	}))
	deps.Configure(deps.Deps{DB: ro, DataDir: dir, UIToken: auth.Fixed(credential), Standalone: true,
		Upstream: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			upstreamCalls++
			upstream.ServeHTTP(w, r)
		}),
	})
	t.Cleanup(deps.Reset)
	h := routes.Handler(http.NotFoundHandler())
	badBody := &unreadableUnauthorizedBody{}
	req := httptest.NewRequest(method, path, badBody)
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != http.StatusUnauthorized || badBody.reads != 0 {
		t.Errorf("unauthorized status=%d body reads=%d", w.Code, badBody.reads)
	}
	for _, c := range []struct {
		name, contentType, raw, message string
		status                          int
	}{
		{"syntax", "application/json", "{", "Failed to parse the request body as JSON", 400},
		{"type", "application/json", `{"disabled":"yes"}`, "Failed to deserialize the JSON body into the target type", 422},
		{"media_type", "text/plain", "{}", "Expected request with", 415},
		{"too_large", "application/json", strings.Repeat(" ", (2<<20)+1), "Failed to buffer the request body: length limit exceeded", 413},
		{"empty_json", "application/json", "", "EOF while parsing a value", 400},
		{"empty_without_type", "", "", "Expected request with", 415},
		{"valid_control", "application/json", `{"disabled":true}`, "kind must be claude | codex | grok | agy | muse", 400},
	} {
		req := httptest.NewRequest(method, path, strings.NewReader(c.raw))
		req.Header.Set("X-AM-Token", credential)
		if c.contentType != "" {
			req.Header.Set("Content-Type", c.contentType)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		if w.Code != c.status || !strings.Contains(w.Body.String(), c.message) {
			t.Errorf("%s: status=%d body=%s want %d with %q", c.name, w.Code, w.Body, c.status, c.message)
		}
		if c.status == http.StatusRequestEntityTooLarge &&
			(w.Header().Get("Content-Type") != "text/plain; charset=utf-8" || w.Body.String() != c.message) {
			t.Errorf("413: content-type=%q body=%s", w.Header().Get("Content-Type"), w.Body)
		}
	}
	if upstreamCalls != 0 {
		t.Errorf("upstream requests=%d want=%d", upstreamCalls, 0)
	}
	if len(events) != 0 {
		t.Errorf("rejected requests emitted %v", events)
	}
}
