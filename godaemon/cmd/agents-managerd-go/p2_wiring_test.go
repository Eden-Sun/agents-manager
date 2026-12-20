package main

import (
	"github.com/Eden-Sun/agents-manager/godaemon/internal/auth"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/routes"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/testdb"
)

var p2Groups = mergeP2Routes(supP2Routes, projP2Routes, botsP2Routes, lifeP2Routes, hostP2Routes, miscP2Routes)

func mergeP2Routes(domains ...map[string][]string) map[string][]string {
	out := map[string][]string{}
	for _, domain := range domains {
		for group, list := range domain {
			out[group] = append(out[group], list...)
		}
	}
	return out
}

const p2Token = "ui-p2-wiring-token"

func p2Setup(t *testing.T) (func(groups, route, token string) (int, []string), []string) {
	t.Helper()
	project := t.TempDir()
	t.Setenv("HOME", t.TempDir())
	dir, ro := testdb.Fresh(t, strings.ReplaceAll(`
INSERT INTO projects(id,path,label,host,created_at) VALUES('p1','PROJECT','p','local','t');
INSERT INTO bots(id,project_id,name,kind,hook_token,created_at) VALUES('b1','p1','b1','claude','tok1','t');
INSERT INTO attachments(id,bot_id,name,mime,size,local_path,agent_path,host,state,created_at) VALUES('att1','b1','a.png','image/png',8,'PROJECT/.agents-manager/attachments/a.png','/x','local','ready','t');
`, "PROJECT", project))
	out := filepath.Join(dir, "outbox", "b1")
	if err := os.MkdirAll(out, 0o755); err != nil {
		t.Fatal(err)
	}
	attached := filepath.Join(project, ".agents-manager", "attachments")
	if err := os.MkdirAll(attached, 0o755); err != nil {
		t.Fatal(err)
	}
	png := []byte("\x89PNG\r\n\x1a\n")
	for _, p := range []string{filepath.Join(out, "a.png"), filepath.Join(project, "a.png"), filepath.Join(attached, "a.png")} {
		if err := os.WriteFile(p, png, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	vapid := `{"private_key":"AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAE"}`
	if err := os.WriteFile(filepath.Join(dir, "vapid.json"), []byte(vapid), 0o600); err != nil {
		t.Fatal(err)
	}
	var seen []string
	deps.Configure(deps.Deps{DB: ro, DataDir: dir, UIToken: auth.Fixed(p2Token), Upstream: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen = append(seen, r.Method+" "+r.URL.Path)
		if r.URL.Path == "/api/healthz" {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		w.WriteHeader(http.StatusTeapot)
	})})
	t.Cleanup(deps.Reset)
	handler := routes.Handler(http.NotFoundHandler())
	do := func(groups, route, token string) (int, []string) {
		t.Setenv(deps.P2GroupsEnv, groups)
		seen = nil
		method, path := p2Target(route)
		target := path
		if strings.HasSuffix(path, "/outbox/file") || strings.HasSuffix(path, "/local-image") {
			target += "?path=a.png"
		}
		if path == "/api/models" {
			target += "?kind=claude-api"
		}
		r := httptest.NewRequest(method, "http://127.0.0.1"+target, nil)
		r.Header.Set("X-AM-Token", token)
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		return w.Code, seen
	}
	names := make([]string, 0, len(p2Groups))
	for g := range p2Groups {
		names = append(names, g)
	}
	slices.Sort(names)
	return do, names
}

var p2Fill = strings.NewReplacer("{claim_id}", "c1", "{item_id}", "i1", "{key}", "bot:b1", "{name}", "cc0", "{kind}", "claude", "{pane_id}", "w1-p1", "{identity}", "cc1")

func p2Target(route string) (string, string) {
	method, pattern, _ := strings.Cut(route, " ")
	id := "p1"
	if strings.HasPrefix(pattern, "/api/bots/") {
		id = "b1"
	}
	if strings.HasPrefix(pattern, "/api/attachments/") {
		id = "att1"
	}
	return method, p2Fill.Replace(strings.ReplaceAll(pattern, "{id}", id))
}

func forwardedOnly(route string, code int, seen []string) bool {
	method, path := p2Target(route)
	return code == http.StatusTeapot && len(seen) == 1 && seen[0] == method+" "+path
}

func TestForwardedOnlyNeedsTheExactExpandedPath(t *testing.T) {
	route := "POST /build-slots/acquire"
	for _, seen := range [][]string{{"POST /unrelated"}, {"POST /build-slots/release"}, {"GET /build-slots/acquire"}, {"GET /api/healthz"}, {"POST /build-slots/acquire", "POST /build-slots/acquire"}} {
		if forwardedOnly(route, http.StatusTeapot, seen) {
			t.Errorf("%v accepted as forwarding %s", seen, route)
		}
	}
	if !forwardedOnly(route, http.StatusTeapot, []string{"POST /build-slots/acquire"}) || !forwardedOnly("DELETE /api/bots/{id}/outbox/file", http.StatusTeapot, []string{"DELETE /api/bots/b1/outbox/file"}) {
		t.Fatal("the exact expanded path must pass")
	}
}

func TestEveryRegisteredWriteRouteBelongsToExactlyOneP2Group(t *testing.T) {
	owner := map[string]string{}
	for group, list := range p2Groups {
		for _, route := range list {
			if other, dup := owner[route]; dup {
				t.Errorf("%s is listed under both %s and %s", route, other, group)
			}
			owner[route] = group
		}
	}
	registered := routes.Patterns()
	for route, group := range owner {
		if !slices.Contains(registered, route) {
			t.Errorf("group %s lists %s but nothing registers it", group, route)
		}
	}
	for _, route := range registered {
		if _, ok := owner[route]; !ok && !strings.HasPrefix(route, "GET ") {
			t.Errorf("write route %s is not listed in any P2 group", route)
		}
	}
}

func TestP2RoutesGoToRustUnlessTheirOwnGroupIsEnabled(t *testing.T) {
	do, names := p2Setup(t)
	for _, group := range names {
		others := slices.DeleteFunc(slices.Clone(names), func(g string) bool { return g == group })
		for _, route := range p2Groups[group] {
			for _, env := range []string{"", strings.Join(others, ",")} {
				for _, token := range []string{p2Token, "not-the-ui-token", ""} {
					if code, seen := do(env, route, token); !forwardedOnly(route, code, seen) {
						t.Errorf("%s with %s=%q token=%q must go to Rust untouched, got %d %v", route, deps.P2GroupsEnv, env, token, code, seen)
					}
				}
			}
		}
	}
}

var p2NeedsRuntime = []string{
	"GET /api/bots/{id}/share",
	"GET /api/build/remote",
	"GET /api/changelog",
	"GET /api/changelog/translation",
	"GET /api/claude-api/balance",
	"GET /api/claude-api/cap",
	"GET /api/claude-api/ledger",
	"GET /api/claude-api/settings",
	"GET /api/claude-update/review",
	"GET /api/codex/stop-hook",
	"GET /api/integration-updates",
	"GET /api/judge/settings",
	"GET /api/judge/shadow",
	"GET /api/mem",
	"GET /api/mem/processes/pane",
	"GET /api/openai-api/balance",
	"GET /api/openai-api/settings",
	"GET /api/gemini-api/settings",
	"GET /api/gemini-api/balance",
	"GET /api/muse-api/settings",
	"GET /api/voice-output/settings",
	"GET /api/quota",
	"GET /api/upstream-updates",
}

func TestP2GroupNameTakesOverItsRoutes(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("remote Cargo answers unsupported_on_windows on Windows (WP7a)")
	}
	do, names := p2Setup(t)
	uncheckedReads := slices.Clone(p2NeedsRuntime)
	for _, group := range names {
		for _, route := range p2Groups[group] {
			code, seen := do(group, route, p2Token)
			if i := slices.Index(uncheckedReads, route); i >= 0 && strings.HasPrefix(route, "GET ") {
				uncheckedReads = slices.Delete(uncheckedReads, i, i+1)
				if !forwardedOnly(route, code, seen) {
					t.Errorf("%s with group %s has no runtime here and must go to Rust untouched, got %d %v", route, group, code, seen)
				}
				continue
			}
			if strings.HasPrefix(route, "GET ") {
				if code != http.StatusOK || len(seen) != 0 {
					t.Errorf("%s with group %s must be served by Go, got %d %v", route, group, code, seen)
				}
				continue
			}
			if slices.Contains(seen, "GET /api/healthz") {
				t.Errorf("%s with group %s must be taken by Go without probing Rust, got %d %v", route, group, code, seen)
			}
		}
	}
	if len(uncheckedReads) != 0 {
		t.Errorf("runtime-dependent GETs missing from the P2 group matrix: %v", uncheckedReads)
	}
}
