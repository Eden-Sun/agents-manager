package updatesread

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/changelog"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps/depstest"
)

func TestFeedsThatAreNotLoadedYetAnswerNotReadyInsteadOfUnhandled(t *testing.T) {
	t.Cleanup(Reset)
	unhandled := depstest.Live(t, deps.Deps{})
	cases := map[string]http.HandlerFunc{"/api/changelog": getChangelog, "/api/upstream-updates": getUpstreamUpdates}
	for path, h := range cases {
		for _, loaded := range []bool{false, true} {
			Reset()
			if loaded {
				current.Store(&Runtime{
					Changelog: func() (func(context.Context, string, string, string, string) changelog.Reply, bool) {
						return nil, false
					},
					Upstream: func() (map[string]any, bool) { return nil, false },
				})
			}
			rec := httptest.NewRecorder()
			h(rec, httptest.NewRequest(http.MethodGet, path, nil))
			if rec.Code != http.StatusServiceUnavailable || rec.Body.String() != `{"error":"not_ready"}` || rec.Header().Get("Retry-After") == "" {
				t.Errorf("%s loaded=%v: %d %q", path, loaded, rec.Code, rec.Body.String())
			}
		}
	}
	if seen := unhandled.Seen(); len(seen) != 0 {
		t.Errorf("requests that reached no Go handler: %v", seen)
	}
}
