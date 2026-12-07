package routes

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func serve(h http.Handler, method, path string) string {
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(method, path, nil))
	return rec.Body.String()
}

func tag(s string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte(s)) })
}

func TestRegisteredRouteWinsOverFallback(t *testing.T) {
	Register(http.MethodGet, "/routes-test/a", tag("registered"))
	h := Handler(tag("fallback"))
	if got := serve(h, http.MethodGet, "/routes-test/a"); got != "registered" {
		t.Fatalf("registered GET = %q, want registered", got)
	}
	if got := serve(h, http.MethodGet, "/routes-test/b"); got != "fallback" {
		t.Fatalf("unregistered GET = %q, want fallback", got)
	}
	if got := serve(h, http.MethodPost, "/routes-test/a"); got != "fallback" {
		t.Fatalf("POST to a GET-only route = %q, want fallback", got)
	}
}

func TestDuplicateRegistrationPanics(t *testing.T) {
	Register(http.MethodGet, "/routes-test/dup", tag("x"))
	defer func() {
		if recover() == nil {
			t.Fatal("second registration of the same method and pattern must panic")
		}
	}()
	Register(http.MethodGet, "/routes-test/dup", tag("y"))
}
