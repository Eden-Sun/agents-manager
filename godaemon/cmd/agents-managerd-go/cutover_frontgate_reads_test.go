package main

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps"
)

var frontgateFirstBatch = []string{
	"/api/capabilities",
	"/api/model-mode",
	"/api/identity-prefs",
	"/api/kind-prefs",
	"/api/drafts",
	"/api/intents",
	"/api/panes",
	"/api/release-triage",
	"/api/translate-records",
	"/api/messages/{id}/translate-record",
	"/api/bots/update-restart",
	"/api/schedules/{id}",
	"/api/schedules/{id}/history",
	"/api/projects/{id}/schedules",
	"/api/projects/{id}/panes",
	"/api/projects/{id}/deleted-bots",
	"/api/projects/{id}/lineage",
	"/api/projects/{id}/lineage/stats",
	"/api/supervisor/approvals",
	"/api/supervisor/leases",
	"/api/supervisor/incidents",
	"/api/supervisor/evidence",
	"/api/supervisor/assignments",
	"/api/supervisor/assignments/{id}",
	"/api/bots/{id}/messages",
}

type frontgateSeen struct {
	method, path, query, probe, token, childSpawn, childToken string
}

type frontgateRust struct {
	*httptest.Server
	mu   sync.Mutex
	seen []frontgateSeen
}

func (f *frontgateRust) took() []frontgateSeen {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := f.seen
	f.seen = nil
	return out
}

func newFrontgateRust(t *testing.T) *frontgateRust {
	t.Helper()
	f := &frontgateRust{}
	f.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/healthz" || r.URL.Path == "/api/settings/external-access" {
			_, _ = io.WriteString(w, `{"ok":true,"available":false}`)
			return
		}
		_, _ = io.Copy(io.Discard, r.Body)
		f.mu.Lock()
		f.seen = append(f.seen, frontgateSeen{
			method: r.Method, path: r.URL.Path, query: r.URL.RawQuery,
			probe: r.Header.Get("X-Fg-Probe"), token: r.Header.Get("X-AM-Token"),
			childSpawn: r.Header.Get("X-AM-Child-Spawn-Id"), childToken: r.Header.Get("X-AM-Child-Token"),
		})
		f.mu.Unlock()
		w.WriteHeader(http.StatusTeapot)
	}))
	t.Cleanup(f.Close)
	return f
}

func frontgateConcrete(pattern string) string {
	return strings.ReplaceAll(pattern, "{id}", "x1")
}

func frontgateAsk(h http.Handler, method, uri string, headers map[string]string) (int, string) {
	r := httptest.NewRequest(method, uri, strings.NewReader("{}"))
	r.Host, r.RemoteAddr = "127.0.0.1:7791", "127.0.0.1:5555"
	if _, set := headers["X-AM-Token"]; !set {
		r.Header.Set("X-AM-Token", cutToken)
	}
	for k, v := range headers {
		if v != "" {
			r.Header.Set(k, v)
		}
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w.Code, w.Header().Get(deps.ServedByHeader)
}

func frontgateHandler(t *testing.T, list []string) (*frontgateRust, http.Handler) {
	t.Helper()
	rust := newFrontgateRust(t)
	t.Setenv(deps.ReadRoutesEnv, strings.Join(list, ","))
	return rust, cutHandler(t, cutDir(t, cutProject("a")), rust.URL, webEmbedded)
}

func TestFrontgateEachListedFirstBatchReadIsAnsweredByGoAndRustNeverSeesIt(t *testing.T) {
	rust, h := frontgateHandler(t, frontgateFirstBatch)
	for _, pattern := range frontgateFirstBatch {
		uri := frontgateConcrete(pattern)
		code, by := frontgateAsk(h, http.MethodGet, uri, nil)
		if by != "go" {
			t.Errorf("GET %s listed: answered by %q (status %d), want go", uri, by, code)
		}
		if seen := rust.took(); len(seen) != 0 {
			t.Errorf("GET %s listed: Rust saw %v, want nothing", uri, seen)
		}
	}
}

func TestFrontgateAnUnlistedReadIsForwardedToRustOnceWithMethodPathQueryAndHeadersUnchanged(t *testing.T) {
	rust, h := frontgateHandler(t, frontgateFirstBatch)
	for _, uri := range []string{"/api/state?x=1", "/api/quota", "/api/projects/x1/ledger?a=1&a=2&b=%20c"} {
		code, _ := frontgateAsk(h, http.MethodGet, uri, map[string]string{"X-Fg-Probe": "kept"})
		seen := rust.took()
		if len(seen) != 1 {
			t.Errorf("GET %s unlisted: Rust saw %d requests %v, want exactly one", uri, len(seen), seen)
			continue
		}
		path, query, _ := strings.Cut(uri, "?")
		want := frontgateSeen{method: "GET", path: path, query: query, probe: "kept", token: cutToken}
		if seen[0] != want {
			t.Errorf("GET %s unlisted: Rust got %+v, want %+v", uri, seen[0], want)
		}
		if code != http.StatusTeapot {
			t.Errorf("GET %s unlisted: status %d, want Rust's answer", uri, code)
		}
	}
}

func TestFrontgateAListedChildReadOnAChildServedRouteIsCheckedByGoAndNeverForwarded(t *testing.T) {
	rust, h := frontgateHandler(t, frontgateFirstBatch)
	child := map[string]string{"X-AM-Token": "", "X-AM-Child-Spawn-Id": "s1", "X-AM-Child-Token": "t1"}
	code, by := frontgateAsk(h, http.MethodGet, "/api/capabilities", child)
	if seen := rust.took(); len(seen) != 0 {
		t.Fatalf("child GET listed on a child-served route: Rust saw %+v, want nothing", seen)
	}
	if by != "go" || code != http.StatusUnauthorized {
		t.Fatalf("child GET listed on a child-served route: answered by %q with %d, want go with 401 for an unknown child", by, code)
	}
}

func TestFrontgateAListedChildReadOnAChildToRustRouteStillReachesRust(t *testing.T) {
	rust, h := frontgateHandler(t, frontgateFirstBatch)
	child := map[string]string{"X-AM-Token": "", "X-AM-Child-Spawn-Id": "s1", "X-AM-Child-Token": "t1"}
	code, _ := frontgateAsk(h, http.MethodGet, "/api/bots/x1/messages", child)
	seen := rust.took()
	want := frontgateSeen{method: "GET", path: "/api/bots/x1/messages", childSpawn: "s1", childToken: "t1"}
	if len(seen) != 1 || seen[0] != want {
		t.Fatalf("child GET on a child-to-Rust route: Rust saw %+v, want exactly %+v", seen, want)
	}
	if code != http.StatusTeapot {
		t.Fatalf("child GET on a child-to-Rust route: status %d, want Rust's answer", code)
	}
}

func TestFrontgateAPostNeverGetsAGo405EvenWhenItsPathIsAnUnlistedReadOnlyRoute(t *testing.T) {
	rust, h := frontgateHandler(t, frontgateFirstBatch)
	for _, route := range []struct{ method, uri string }{
		{http.MethodPost, "/api/quota"},
		{http.MethodPut, "/api/quota"},
	} {
		code, by := frontgateAsk(h, route.method, route.uri, nil)
		seen := rust.took()
		if len(seen) != 1 || seen[0].method != route.method || seen[0].path != route.uri {
			t.Errorf("%s %s: Rust saw %+v, want exactly one %s %s", route.method, route.uri, seen, route.method, route.uri)
		}
		if code == http.StatusMethodNotAllowed || by == "go" {
			t.Errorf("%s %s: answered by Go with %d, want Rust's answer", route.method, route.uri, code)
		}
	}
}
