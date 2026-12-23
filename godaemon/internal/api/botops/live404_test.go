package botops

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps/depstest"
)

func TestBotOperationWithAnInvalidUTF8IDIsRefusedLikeAxumInsteadOfForwarded(t *testing.T) {
	unhandled := depstest.Live(t, deps.Deps{})
	r := httptest.NewRequest(http.MethodPut, "/api/bots/%ff/role", nil)
	r.SetPathValue("id", "\xff")
	w := httptest.NewRecorder()
	wired(func(*Runtime) error { return nil }, func(http.ResponseWriter, *http.Request, *Runtime) { t.Fatal("served an invalid id") }).ServeHTTP(w, r)
	if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), "Invalid URL: Invalid UTF-8 in `id`") {
		t.Fatalf("got %d %s", w.Code, w.Body.String())
	}
	if seen := unhandled.Seen(); len(seen) != 0 {
		t.Fatalf("requests that reached no Go handler: %v", seen)
	}
}
