package hostlogin

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps/depstest"
)

func TestLiveUnwiredFieldsAnswer503InsteadOfForwarding(t *testing.T) {
	Configure(Runtime{})
	t.Cleanup(Reset)
	unhandled := depstest.Live(t, deps.Deps{})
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
	for name, h := range routes {
		rec := call(name, h)
		if rec.Code != http.StatusServiceUnavailable || rec.Body.String() != `{"error":"unavailable","reason":"live_not_wired"}` {
			t.Fatalf("%s in live: %d %s", name, rec.Code, rec.Body.String())
		}
	}
	if seen := unhandled.Seen(); len(seen) != 0 {
		t.Fatalf("requests that reached no Go handler: %v", seen)
	}
}
