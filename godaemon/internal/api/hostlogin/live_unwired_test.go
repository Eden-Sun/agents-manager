package hostlogin

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps"
)

func TestLiveUnwiredFieldsAnswer503InsteadOfForwarding(t *testing.T) {
	var forwarded int
	up := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		forwarded++
		w.WriteHeader(http.StatusTeapot)
	})
	Configure(Runtime{})
	t.Cleanup(Reset)
	t.Cleanup(deps.Reset)
	routes := map[string]handler{
		"login": identityAuth(false), "recheck": recheck, "agy": agyLogout,
		"kind": kindLogout, "prelogin": prelogin, "install": installTool,
	}
	call := func(name string, h handler) *httptest.ResponseRecorder {
		r := httptest.NewRequest(http.MethodPost, "/api/hosts/m4p/x", nil)
		r.SetPathValue("name", "m4p")
		r.SetPathValue("kind", "claude")
		r.SetPathValue("identity", "default")
		rec := httptest.NewRecorder()
		serve(h).ServeHTTP(rec, r)
		return rec
	}
	deps.Configure(deps.Deps{Upstream: up})
	for name, h := range routes {
		if rec := call(name, h); rec.Code != http.StatusTeapot {
			t.Fatalf("%s outside live: %d %s", name, rec.Code, rec.Body.String())
		}
	}
	deps.Configure(deps.Deps{Upstream: up, Standalone: true, Live: true})
	for name, h := range routes {
		rec := call(name, h)
		if rec.Code != http.StatusServiceUnavailable || rec.Body.String() != `{"error":"unavailable","reason":"live_not_wired"}` {
			t.Fatalf("%s in live: %d %s", name, rec.Code, rec.Body.String())
		}
	}
	if forwarded != len(routes) {
		t.Fatalf("forwarded %d, want %d (only outside live)", forwarded, len(routes))
	}
}
