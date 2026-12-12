package deps_test

import (
	"github.com/Eden-Sun/agents-manager/godaemon/internal/auth"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/proxy"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/routes"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/testdb"
)

const (
	routeToken   = "ui-route-token"
	startingBody = `{"error":"starting","message":"daemon startup is still in progress"}`
)

var served = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	_, _ = w.Write([]byte("go:" + string(body)))
})

func init() {
	deps.Route("/test/read", deps.UserOnly, served)
	deps.Route("/test/read-proxied", deps.UserAndProxiedBot, served)
	deps.RouteWrite(http.MethodPost, "/test/write", "testgroup", deps.UserAndProxiedBot, served)
}

type rust struct {
	ready bool
	seen  []string
}

func (u *rust) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	u.seen = append(u.seen, r.Method+" "+r.URL.Path)
	switch {
	case !u.ready:
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Retry-After", "1")
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = w.Write([]byte(startingBody))
	case r.URL.Path == "/api/healthz":
		_, _ = w.Write([]byte(`{"ok":true}`))
	default:
		w.WriteHeader(http.StatusTeapot)
	}
}

func configure(t *testing.T, upstream http.Handler) {
	t.Helper()
	_, ro := testdb.Fresh(t, "")
	deps.Configure(deps.Deps{DB: ro, UIToken: auth.Fixed(routeToken), Upstream: upstream})
	t.Cleanup(deps.Reset)
}

func send(method, path, host string, headers ...string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, path, strings.NewReader("payload"))
	r.Host = host
	r.Header.Set("X-AM-Token", routeToken)
	for i := 0; i+1 < len(headers); i += 2 {
		r.Header.Set(headers[i], headers[i+1])
	}
	w := httptest.NewRecorder()
	routes.Handler(http.NotFoundHandler()).ServeHTTP(w, r)
	return w
}

func TestBrowserOriginAndLanHostAreServedByGo(t *testing.T) {
	up := &rust{ready: true}
	configure(t, up)
	for _, path := range []string{"/test/read", "/test/read-proxied"} {
		for _, c := range [][2]string{{"127.0.0.1:7788", "http://127.0.0.1:7788"}, {"100.80.47.75:7788", "http://100.80.47.75:7788"}, {"agm.ts.net", ""}} {
			var headers []string
			if c[1] != "" {
				headers = []string{"Origin", c[1]}
			}
			if w := send("GET", path, c[0], headers...); w.Code != 200 {
				t.Fatalf("%s %v = %d %s", path, c, w.Code, w.Body)
			}
		}
		if w := send("GET", path, "127.0.0.1", "X-AM-Child-Token", "x"); w.Code != http.StatusForbidden || !strings.Contains(w.Body.String(), "child_scope_denied") {
			t.Fatalf("child on %s = %d", path, w.Code)
		}
	}
	if len(up.seen) != 0 {
		t.Fatal(up.seen)
	}
}

func TestWriteRouteWaitsForRust(t *testing.T) {
	t.Setenv(deps.P2GroupsEnv, "testgroup")
	up := &rust{}
	configure(t, up)
	w := send("POST", "/test/write", "127.0.0.1", "Origin", "http://127.0.0.1")
	if w.Code != 503 || w.Body.String() != startingBody || w.Header().Get("Retry-After") != "1" || w.Header().Get("Content-Type") != "application/json" {
		t.Fatal(w.Code, w.Body, w.Header())
	}
	up.ready = true
	if w := send("POST", "/test/write", "127.0.0.1"); w.Code != 200 || w.Body.String() != "go:payload" {
		t.Fatal(w.Code, w.Body)
	}
	if strings.Join(up.seen, ",") != "GET /api/healthz,GET /api/healthz" {
		t.Fatal(up.seen)
	}
}

func TestWriteRouteForwardsWithoutProbingWhenOffOrNotAUser(t *testing.T) {
	up := &rust{ready: true}
	configure(t, up)
	t.Setenv(deps.P2GroupsEnv, "other")
	send("POST", "/test/write", "127.0.0.1")
	t.Setenv(deps.P2GroupsEnv, "testgroup")
	send("POST", "/test/write", "127.0.0.1", "X-AM-Token", "wrong")
	if strings.Join(up.seen, ",") != "POST /test/write,POST /test/write" {
		t.Fatal(up.seen)
	}
}

func TestWriteRouteRefusesWhenRustIsDown(t *testing.T) {
	t.Setenv(deps.P2GroupsEnv, "testgroup")
	dead := httptest.NewServer(http.NotFoundHandler())
	dead.Close()
	up, err := proxy.New(dead.URL)
	if err != nil {
		t.Fatal(err)
	}
	configure(t, up)
	if w := send("POST", "/test/write", "127.0.0.1"); w.Code != 502 || strings.HasPrefix(w.Body.String(), "go:") {
		t.Fatal(w.Code, w.Body)
	}
}
