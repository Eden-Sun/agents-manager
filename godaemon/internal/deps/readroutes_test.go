package deps_test

import (
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps"
)

func init() {
	deps.RouteGroup("/test/mixed/{id}", "mixed", deps.UserAndProxiedBot, served)
	deps.RouteWrite(http.MethodPost, "/test/mixed/{id}", "mixed", deps.UserAndProxiedBot, served)
	deps.RouteWrite(http.MethodDelete, "/test/mixed/{id}", "mixed", deps.UserAndProxiedBot, served)
	deps.RouteGroup("/test/mixed-other", "mixed", deps.UserAndProxiedBot, served)
	deps.RouteGroup("/test/self", "mixed", deps.SelfAuthenticated, served)
}

func setReads(t *testing.T, list *string) {
	t.Helper()
	t.Setenv(deps.ReadRoutesEnv, "")
	if list == nil {
		if err := os.Unsetenv(deps.ReadRoutesEnv); err != nil {
			t.Fatal(err)
		}
		return
	}
	t.Setenv(deps.ReadRoutesEnv, *list)
}

func TestReadRoutesDecideWhichGETsGoServes(t *testing.T) {
	str := func(s string) *string { return &s }
	all := []string{"GET /test/read", "HEAD /test/read", "GET /test/read-proxied", "GET /test/mixed/1", "POST /test/mixed/1", "DELETE /test/mixed/1", "GET /test/mixed-other", "GET /test/self", "POST /test/write"}
	for _, c := range []struct {
		name   string
		reads  *string
		groups string
		owned  string
	}{
		{"unset, groups off", nil, "", "GET /test/read,HEAD /test/read,GET /test/read-proxied"},
		{"unset, group on", nil, "mixed", "GET /test/read,HEAD /test/read,GET /test/read-proxied,GET /test/mixed/1,POST /test/mixed/1,DELETE /test/mixed/1,GET /test/mixed-other,GET /test/self"},
		{"empty", str(""), "", ""},
		{"blank items", str(" , "), "", ""},
		{"empty, group on", str(""), "mixed", "POST /test/mixed/1,DELETE /test/mixed/1"},
		{"one ungrouped", str("/test/read"), "", "GET /test/read,HEAD /test/read"},
		{"one grouped GET, group off", str(" /test/mixed/{id} "), "", "GET /test/mixed/1"},
		{"one grouped GET, another group on", str("/test/mixed/{id}"), "testgroup", "GET /test/mixed/1,POST /test/write"},
		{"two", str("/test/mixed/{id}, /test/read-proxied"), "", "GET /test/read-proxied,GET /test/mixed/1"},
	} {
		t.Run(c.name, func(t *testing.T) {
			up := &rust{ready: true}
			configure(t, up)
			setReads(t, c.reads)
			t.Setenv(deps.P2GroupsEnv, c.groups)
			var owned []string
			for _, route := range all {
				method, path, _ := strings.Cut(route, " ")
				up.seen = nil
				w := send(method, path, "127.0.0.1")
				byGo := w.Code == http.StatusOK && !strings.Contains(strings.Join(up.seen, ","), route)
				if !byGo && (w.Code != http.StatusTeapot || strings.Join(up.seen, ",") != route) {
					t.Errorf("%s = %d, upstream saw %v", route, w.Code, up.seen)
				}
				if claimed, _, _ := deps.IsGoOwnedRoute(httptest.NewRequest(method, path, nil)); claimed != byGo {
					t.Errorf("IsGoOwnedRoute(%s) = %v but served by Go = %v", route, claimed, byGo)
				}
				if byGo {
					owned = append(owned, route)
				}
			}
			if got := strings.Join(owned, ","); got != c.owned {
				t.Errorf("Go served %s\nwant %s", got, c.owned)
			}
		})
	}
}

func TestAnUnlistedGETReachesRustBeforeAuthentication(t *testing.T) {
	up := &rust{ready: true}
	configure(t, up)
	none := ""
	setReads(t, &none)
	if w := send("GET", "/test/read", "127.0.0.1", "X-AM-Token", "wrong"); w.Code != http.StatusTeapot {
		t.Fatalf("unlisted GET with a bad token = %d, want Rust to answer", w.Code)
	}
	listed := "/test/read"
	setReads(t, &listed)
	if w := send("GET", "/test/read", "127.0.0.1", "X-AM-Token", "wrong"); w.Code != http.StatusUnauthorized {
		t.Fatalf("listed GET with a bad token = %d, want Go's 401", w.Code)
	}
}

func TestCheckReadRoutesNamesEveryUnknownPattern(t *testing.T) {
	for list, unknown := range map[string][]string{
		"":                                   nil,
		"/test/read, /test/mixed/{id}":       nil,
		"/test/read,/test/nope":              {"/test/nope"},
		"/test/write":                        {"/test/write"},
		"/test/mixed/{other}":                {"/test/mixed/{other}"},
		"GET /test/read,/test/mixed/1,/a/b/": {"GET /test/read", "/test/mixed/1", "/a/b/"},
	} {
		setReads(t, &list)
		err := deps.CheckReadRoutes()
		if (err != nil) != (len(unknown) > 0) {
			t.Errorf("%q: err = %v", list, err)
			continue
		}
		for _, p := range unknown {
			if !strings.Contains(err.Error(), p) {
				t.Errorf("%q: %v does not name %s", list, err, p)
			}
		}
	}
	setReads(t, nil)
	if err := deps.CheckReadRoutes(); err != nil {
		t.Fatal(err)
	}
}
