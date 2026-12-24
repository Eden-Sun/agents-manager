package aiapi

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps/depstest"
)

type brokenBody struct{}

func (brokenBody) Read([]byte) (int, error) { return 0, errors.New("connection reset") }

func (brokenBody) Close() error { return nil }

func TestRustOnlyFailuresAnswerInLiveInsteadOfTheUpstreamNotFound(t *testing.T) {
	current.Store(&Runtime{})
	t.Cleanup(Reset)
	unhandled := depstest.Live(t, deps.Deps{})
	cases := []struct {
		name    string
		h       handler
		status  int
		message string
	}{
		{"unreadable body", func(_ *Runtime, r *http.Request) (map[string]any, error) {
			var in map[string]any
			return nil, readJSON(r, &in)
		}, http.StatusBadRequest, "Failed to buffer the request body: error reading a body from connection"},
		{"config unreadable", func(*Runtime, *http.Request) (map[string]any, error) {
			return nil, onlyRust(errConfigUnreadable)
		}, http.StatusBadGateway, errConfigUnreadable.Error()},
	}
	for _, c := range cases {
		r := httptest.NewRequest(http.MethodPost, "/api/claude-api/settings", nil)
		r.Body = brokenBody{}
		r.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		serve(c.h).ServeHTTP(w, r)
		var out map[string]any
		if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil || w.Code != c.status || out["message"] != c.message {
			t.Errorf("%s: code %d body %s", c.name, w.Code, w.Body.String())
		}
	}
	if seen := unhandled.Seen(); len(seen) != 0 {
		t.Errorf("requests that reached no Go handler: %v", seen)
	}
}
